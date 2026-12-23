package subagent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"freeman/internal/agent"
	"freeman/internal/format"
	"freeman/internal/prompt"
	"freeman/internal/provider"
	"freeman/internal/repository"
	runmgr "freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// launchOptions は launch のモードを表す。
type launchOptions struct {
	// async は started を即座に返す非同期実行。このときのみ単一タスク。
	async bool
}

// launch は 1 タスクを run.Manager へ登録して実行する一本化した経路。
//
// 順序は「run ID 採番 → 子セッション作成 → 子ターン作成 → subagent_runs 作成 →
// run.Manager 登録 →（必要なら）完了待ち」（§4.3.1）。
// 同期（async=false）のときは handle.done を待って確定済み Outcome を返し、
// 非同期のときは started の Outcome を返す。同時実行枠の不足は error で返し、
// 予算超過は skipped の Outcome を返す（子セッションも run 行も作らない、R-SUB-11）。
// finishTask は起動失敗・skipped のときはここで、成功時は Exec の確定時に 1 回だけ呼ぶ。
func (m *Manager) launch(ctx context.Context, c *call, task preparedTask, opts launchOptions) (Outcome, *subagentHandle, error) {
	outcome := newOutcome(task, c.parent.ID())
	runID, err := newRunID()
	if err != nil {
		c.finishTask()
		return outcome, nil, fmt.Errorf("start subagent: %w", err)
	}
	outcome.RunID = runID
	outcome.Async = opts.async

	// 同時実行枠を先行取得する（子セッションを作る前に弾く）。解放は Exec の defer へ移譲する。
	if opts.async {
		if !tryAcquire(m.sem) {
			c.finishTask()
			return outcome, nil, errors.New("subagent concurrency limit reached")
		}
		// 起動の途中で親が停止したら、子を作らずに中断として返す（R-SUB-9）。
		// 非同期の子は親の context から切り離されて動くため、この時点で止める。
		if ctx.Err() != nil {
			c.finishTask()
			outcome.Status = StatusInterrupted
			outcome.Error = "subagent interrupted"
			outcome.Failed = true
			return outcome, nil, nil
		}
	} else if !acquire(ctx, m.sem) {
		c.finishTask()
		outcome.Status = StatusInterrupted
		outcome.Error = "subagent interrupted while waiting"
		outcome.Failed = true
		return outcome, nil, nil
	}
	// Exec 側で解放するまでの間、開始失敗時に解放する。
	launchOK := false
	defer func() {
		if !launchOK {
			<-m.sem
		}
	}()

	if !c.startTask() {
		// 子セッションも subagent_runs も作らずに skipped を返す（R-SUB-11）。sem は defer が解放する。
		outcome.Status = StatusSkipped
		outcome.Error = "call budget exceeded"
		c.finishTask()
		return outcome, nil, nil
	}

	// 親 ctx から切り離した短命 ctx で、子セッションと行を作る（§4.3）。
	setupCtx, setupCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer setupCancel()

	// setupCtx は親のキャンセルを引き継がないため、子を作る前に親の停止を確認する。
	if ctx.Err() != nil {
		c.finishTask()
		outcome.Status = StatusInterrupted
		outcome.Error = "subagent interrupted"
		outcome.Failed = true
		return outcome, nil, nil
	}

	// 親の設定を複製し、子用の上限へ差し替える（§4.4.1）。保存は CreateInput.Snapshot で渡す。
	childCfg, snapshot := childConfigsWithEffort(c.cfg, task.reasoningEffort)
	child, err := m.sessions.Create(setupCtx, session.CreateInput{
		CWD:          c.cwd,
		Provider:     task.provider,
		Model:        task.model,
		Kind:         repository.KindSubagent,
		ParentID:     c.parent.ID(),
		ParentTurnID: c.turnID,
		Preset:       task.preset,
		Title:        task.title,
		Snapshot:     snapshot,
	})
	if err != nil {
		c.finishTask()
		return c.launchFailure(outcome, fmt.Errorf("create subagent session: %w", err)), nil, nil
	}
	outcome.ChildSessionID = child.ID()

	rowCreated := false
	cleanup := func(reason string, suppress bool) {
		if outcome.ChildTurnID != "" {
			_ = child.Interrupt(context.WithoutCancel(setupCtx), outcome.ChildTurnID, reason)
		}
		if rowCreated {
			oc := outcome
			oc.Status = StatusFailed
			oc.Error = reason
			oc.SuppressNotify = suppress
			if err := m.store.finish(context.WithoutCancel(setupCtx), runID, oc); err != nil {
				m.logger.Warn("サブエージェントの後片付け確定に失敗しました",
					"run_id", runID, "session_id", child.ID(), "error", err)
			}
		}
	}
	failLaunch := func(err error) (Outcome, *subagentHandle, error) {
		cleanup(err.Error(), true)
		c.finishTask()
		if opts.async {
			return outcome, nil, err
		}
		return c.launchFailure(outcome, err), nil, nil
	}
	// interruptLaunch は起動途中で親が停止したとき、子 run を起動せずに後片付けする。
	interruptLaunch := func() (Outcome, *subagentHandle, error) {
		reason := "subagent interrupted"
		outcome.Status = StatusInterrupted
		outcome.Error = reason
		outcome.Failed = true
		if outcome.ChildTurnID != "" {
			_ = child.Interrupt(context.WithoutCancel(setupCtx), outcome.ChildTurnID, reason)
		}
		if rowCreated {
			// 起動前に止めた run は親へ通知しない（cleanup と同じ扱い）。
			ok := outcome
			ok.SuppressNotify = true
			if err := m.store.finish(context.WithoutCancel(setupCtx), runID, ok); err != nil {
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

	client, err := m.newChat(task.provider, c.cfg.Providers[task.provider], provider.Options{
		SessionID:      child.ID(),
		Logger:         m.logger,
		Retry:          retryPolicy(c.cfg),
		ModelProtocols: m.models.ModelProtocols(task.provider),
	})
	if err != nil {
		return failLaunch(err)
	}
	system, err := ChildSystem(c.parent.ID(), prompt.Options{
		TranscriptPath: child.TranscriptPath(),
		AppendPrompt:   c.cfg.Agent.SystemPromptAppend,
	})
	if err != nil {
		return failLaunch(err)
	}
	contextOptions := ChildContext(c.parent, child)
	// reporter は子の進捗の縮約。停止しなかった子の進捗は以後無効化する（R-SUB-9）。
	reporter := &progress{call: c, task: task}

	handle := &subagentHandle{
		runID:          runID,
		childSessionID: child.ID(),
		parentID:       c.parent.ID(),
		startedAt:      time.Now(),
		done:           make(chan struct{}),
	}
	var emitterPtr atomic.Pointer[runmgr.Emitter]

	ag, err := agent.New(agent.Options{
		Session:      child,
		Chat:         client,
		Config:       childCfg,
		Models:       m.models,
		SystemPrompt: system,
		Context:      &contextOptions,
		// MCP 一覧は call で 1 回だけ取ったものを共有する。subagent は渡さない。
		ExtraTools: c.mcp,
		// 子ターンは自分のターンで予算を作り直す（親の消費は引き継がない、R-MCP-17）。
		MCPMaxCallsPerTurn:  childCfg.MCP.MaxCallsPerTurn,
		WrapUpOnMaxDuration: true,
		MaxDurationMin:      m.maxDurationMinFn(c.cfg.Subagent.MaxDurationMin),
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
			OnStatus: func(line string) {
				_ = line
			},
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

	turn, err := ag.StartTurn(setupCtx, transcript.TextContent(task.task))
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
	if !m.createRunRow(setupCtx, c, task, child, turn, runID, opts.async) {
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
			Title:     task.title,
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
			res, abandoned := m.executeChild(runCtx, c, task, child, ag, turn, reporter, oc, started)
			if abandoned {
				handle.abandoned.Store(true)
				if opts.async {
					// 非同期では done を閉じない（DB 上 running のまま、起動時回復に委ねる）。
					return runmgr.Outcome{
						Status:  runmgr.StatusError,
						Error:   res.Error,
						Summary: excerptText(res.Text),
					}
				}
				// 同期では handle を閉じて呼び出し側を解放する。DB 行は running のまま。
				finalize(res)
				return runmgr.Outcome{
					Status:  runmgr.StatusError,
					Error:   res.Error,
					Summary: excerptText(res.Text),
				}
			}
			finalize(res)
			m.pruneHandles()
			if opts.async {
				m.notifyFinished(c.parent.ID(), runID, task, res)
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
		launchOK = true // 以後の解放は Exec の defer が担う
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
		// 親のキャンセルは run.Manager 経由では伝わらないため、ここで止める。
		_ = m.runs.Stop(turn.ID)
		<-handle.done
		return handle.outcome, handle, nil
	}
}

// launchFailure は launch の失敗を Outcome にする（setup 失敗は failed）。
func (c *call) launchFailure(outcome Outcome, err error) Outcome {
	return fail(outcome, StatusFailed, err.Error())
}

// launchSync は同期実行用の launch 呼び出し（Outcome を直接返す）。
func (m *Manager) launchSync(ctx context.Context, c *call, task preparedTask) (Outcome, error) {
	outcome, _, err := m.launch(ctx, c, task, launchOptions{})
	return outcome, err
}
