package subagent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/format"
	"freeman/internal/prompt"
	runmgr "freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// launchResume は既存の子セッションへ新しいターンを追加する launch 経路。
//
// 子セッションは作らず、設定は子のスナップショットから解決した childCfg を使う（D2-5）。
// 同期・非同期とも run.Manager の Exec 経路を通り、同期のときは handle.done を待つ。
func (m *Manager) launchResume(ctx context.Context, c *call, child *session.Session, childCfg *config.Config, prepared preparedTask, opts launchOptions) (Outcome, *subagentHandle, error) {
	outcome := newOutcome(prepared, c.parent.ID())
	runID, err := newRunID()
	if err != nil {
		c.finishTask()
		return outcome, nil, err
	}
	outcome.RunID = runID
	outcome.Async = opts.async
	outcome.ChildSessionID = child.ID()

	// 同時実行枠を先行取得する。解放は Exec の defer へ移譲する。
	if opts.async {
		if !tryAcquire(m.sem) {
			c.finishTask()
			return outcome, nil, errors.New("subagent concurrency limit reached")
		}
	} else if !acquire(ctx, m.sem) {
		c.finishTask()
		outcome.Status = StatusInterrupted
		outcome.Error = "subagent interrupted while waiting"
		outcome.Failed = true
		return outcome, nil, nil
	}
	launchOK := false
	defer func() {
		if !launchOK {
			<-m.sem
		}
	}()

	if !c.startTask() {
		outcome.Status = StatusSkipped
		outcome.Error = "call budget exceeded"
		c.finishTask()
		return outcome, nil, nil
	}

	setupCtx, setupCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer setupCancel()

	// setupCtx は親のキャンセルを引き継がないため、起動前に親の停止を確認する。
	if ctx.Err() != nil {
		c.finishTask()
		outcome.Status = StatusInterrupted
		outcome.Error = "subagent interrupted"
		outcome.Failed = true
		return outcome, nil, nil
	}

	rowCreated := false
	cleanup := func(reason string) {
		if outcome.ChildTurnID != "" {
			_ = child.Interrupt(context.WithoutCancel(setupCtx), outcome.ChildTurnID, reason)
		}
		if rowCreated {
			oc := outcome
			oc.Status = StatusFailed
			oc.Error = reason
			oc.SuppressNotify = true
			_ = m.store.finish(context.WithoutCancel(setupCtx), runID, oc)
		}
	}
	failLaunch := func(err error) (Outcome, *subagentHandle, error) {
		cleanup(err.Error())
		c.finishTask()
		if opts.async {
			return outcome, nil, err
		}
		return c.launchFailure(outcome, err), nil, nil
	}
	// interruptLaunch は起動途中で親が停止したとき、子 run を起動せずに後片付けする。
	interruptLaunch := func() (Outcome, *subagentHandle, error) {
		reason := "subagent interrupted"
		if outcome.ChildTurnID != "" {
			_ = child.Interrupt(context.WithoutCancel(setupCtx), outcome.ChildTurnID, reason)
		}
		outcome.Status = StatusInterrupted
		outcome.Error = reason
		outcome.Failed = true
		if rowCreated {
			// 起動前に止めた run は親へ通知しない（cleanup と同じ扱い）。
			oc := outcome
			oc.SuppressNotify = true
			if err := m.store.finish(context.WithoutCancel(setupCtx), runID, oc); err != nil {
				m.logger.Warn("サブエージェントの後片付け確定に失敗しました",
					"run_id", runID, "session_id", child.ID(), "error", err)
			}
		}
		m.unregisterHandle(runID)
		c.finishTask()
		return outcome, nil, nil
	}

	if ctx.Err() != nil {
		return interruptLaunch()
	}

	client, err := m.newChat(prepared.provider, childCfg.Providers[prepared.provider], providerOptionsFor(m, childCfg, prepared.provider, child.ID()))
	if err != nil {
		return failLaunch(err)
	}
	system, err := ChildSystem(c.parent.ID(), prompt.Options{
		TranscriptPath: child.TranscriptPath(),
		AppendPrompt:   childCfg.Agent.SystemPromptAppend,
	})
	if err != nil {
		return failLaunch(err)
	}
	contextOptions := ChildContext(c.parent, child)
	reporter := &progress{call: c, task: prepared}

	handle := &subagentHandle{
		runID:          runID,
		childSessionID: child.ID(),
		parentID:       c.parent.ID(),
		startedAt:      time.Now(),
		done:           make(chan struct{}),
	}
	var emitterPtr atomic.Pointer[runmgr.Emitter]

	ag, err := agent.New(agent.Options{
		Session:             child,
		Chat:                client,
		Config:              childCfg,
		Models:              m.models,
		SystemPrompt:        system,
		Context:             &contextOptions,
		ExtraTools:          c.mcp,
		MCPMaxCallsPerTurn:  childCfg.MCP.MaxCallsPerTurn,
		WrapUpOnMaxDuration: true,
		MaxDurationMin:      m.maxDurationMinFn(childCfg.Subagent.MaxDurationMin),
		Events: agent.Events{
			OnDelta: func(text string) {
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Delta(text)
				}
			},
			OnSnapshot: func(text string) {
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Snapshot(text)
				}
			},
			OnPhase: func(phase string) {
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Phase(phase)
				}
			},
			OnTool: func(event agent.ToolEvent) {
				if event.Phase == agent.ToolStarted && !opts.async {
					reporter.send(event.Name+": "+event.Summary, true)
				}
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Tool(runmgr.ToolStateFromEvent(event))
				}
			},
			OnStatusInfo: func(info agent.StatusInfo) {
				handle.calls.Store(int64(info.Turn))
				if !opts.async {
					reporter.send(fmt.Sprintf("%d calls · %s",
						info.Turn, format.FormatDuration(info.Elapsed.Milliseconds())), false)
				}
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Status(runmgr.StatusFromInfo(info))
				}
			},
			OnStatus: func(line string) { _ = line },
			OnUsage: func(usage session.Usage) {
				if emitter := emitterPtr.Load(); emitter != nil {
					emitter.Usage(runmgr.UsageFromSession(usage))
				}
			},
		},
		Logger: m.logger,
	})
	if err != nil {
		return failLaunch(err)
	}

	turn, err := ag.StartTurn(setupCtx, transcript.TextContent(prepared.task))
	if err != nil {
		return failLaunch(err)
	}
	outcome.ChildTurnID = turn.ID
	handle.childTurnID = turn.ID
	if ctx.Err() != nil {
		return interruptLaunch()
	}

	// 行を作る前に handle を登録し、起動途中の停止要求を取りこぼさないようにする。
	m.registerHandle(handle)
	if !m.createRunRow(setupCtx, c, prepared, child, turn, runID, opts.async) {
		m.unregisterHandle(runID)
		return failLaunch(errors.New("create subagent run"))
	}
	rowCreated = true
	if ctx.Err() != nil || handle.stopRequested.Load() {
		return interruptLaunch()
	}

	started := time.Now()
	startErr := m.runs.Start(runmgr.StartInput{
		TurnID:    turn.ID,
		SessionID: child.ID(),
		Meta: runmgr.Meta{
			TurnID:    turn.ID,
			Model:     child.Model(),
			Provider:  child.Provider(),
			Title:     prepared.title,
			StartedAt: turn.StartedAt,
		},
		Turn: runmgr.TurnState{ID: turn.ID, Seq: turn.Seq, Status: runmgr.StatusRunning},
		SavePartial: func(runCtx context.Context, text string) error {
			return child.SaveAssistantPartial(runCtx, turn.ID, text)
		},
		Exec: func(runCtx context.Context, emitter *runmgr.Emitter) runmgr.Outcome {
			defer func() { <-m.sem }()
			var finalizeOnce sync.Once
			finalize := func(res Outcome) {
				finalizeOnce.Do(func() {
					handle.closeDone(res)
					c.finishTask()
				})
			}
			defer func() {
				if r := recover(); r != nil {
					m.logger.Error("サブエージェント実行で panic が発生しました", "panic", r)
					oc := outcome
					oc.Status = StatusFailed
					oc.Error = "subagent panicked"
					oc.Failed = true
					finalize(oc)
					panic(r)
				}
			}()
			emitterPtr.Store(emitter)
			defer emitterPtr.Store(nil)

			oc := outcome
			oc.Elapsed = 0
			res, abandoned := m.executeChild(runCtx, c, prepared, child, ag, turn, reporter, oc, started)
			if abandoned {
				handle.abandoned.Store(true)
				if opts.async {
					// 非同期では done を閉じない（DB 上 running のまま、起動時回復に委ねる）。
					return runmgr.Outcome{Status: runmgr.StatusError, Error: res.Error, Summary: excerptText(res.Text)}
				}
				// 同期では handle を閉じて呼び出し側を解放する。DB 行は running のまま。
				finalize(res)
				return runmgr.Outcome{Status: runmgr.StatusError, Error: res.Error, Summary: excerptText(res.Text)}
			}
			finalize(res)
			m.pruneHandles()
			if opts.async {
				m.notifyFinished(c.parent.ID(), runID, prepared, res)
			}
			return runmgr.Outcome{
				Status:  runmgrStatus(res.Status),
				Error:   res.Error,
				Summary: excerptText(res.Text),
				Usage:   runmgr.UsageFromSession(res.Usage),
			}
		},
	})
	if startErr == nil {
		launchOK = true
	}
	if startErr != nil {
		m.unregisterHandle(runID)
		return failLaunch(errors.New("subagent concurrency limit reached"))
	}

	// 起動直後に親の停止・停止要求があったら、返す前に子を止める（Start までの窓対策）。
	if (ctx.Err() != nil || handle.stopRequested.Load()) && m.runs.Stop(turn.ID) {
		if opts.async {
			outcome.Status = StatusInterrupted
			outcome.Error = "subagent interrupted"
			outcome.Failed = true
			return outcome, handle, nil
		}
		<-handle.done
		return handle.outcome, handle, nil
	}
	if opts.async {
		return outcome, handle, nil
	}
	select {
	case <-handle.done:
		return handle.outcome, handle, nil
	case <-ctx.Done():
		_ = m.runs.Stop(turn.ID)
		<-handle.done
		return handle.outcome, handle, nil
	}
}
