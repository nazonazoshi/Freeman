package subagent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
)

// ActionResult は管理アクション（status / wait / stop / output）の結果。
type ActionResult struct {
	Text   string
	Failed bool
}

// failText は失敗の ActionResult を返す。
func failText(format string, args ...any) ActionResult {
	return ActionResult{Text: "ERROR: " + fmt.Sprintf(format, args...), Failed: true}
}

// Status は id があれば1件、無ければ直近10件の status 行を返す。
func (m *Manager) Status(ctx context.Context, parentID, id string) (ActionResult, error) {
	if id != "" {
		row, err := m.getRun(ctx, id)
		if err != nil {
			return ActionResult{}, err
		}
		if row == nil {
			return failText("subagent not found: %s", id), nil
		}
		return ActionResult{Text: m.statusLine(row)}, nil
	}
	rows, err := m.store.runs.ListRecentByParent(ctx, parentID, 10)
	if err != nil {
		return ActionResult{}, fmt.Errorf("サブエージェント実行の取得に失敗しました: %w", err)
	}
	if len(rows) == 0 {
		return ActionResult{Text: "no subagents"}, nil
	}
	lines := make([]string, 0, len(rows))
	for i := range rows {
		lines = append(lines, "  "+m.statusLine(&rows[i]))
	}
	return ActionResult{Text: strings.Join(lines, "\n")}, nil
}

// Wait は完了まで待つ。timeoutMs を過ぎたら running のまま成功扱いで返す（D2-3）。
func (m *Manager) Wait(ctx context.Context, id string, timeoutMs int) (ActionResult, error) {
	if timeoutMs <= 0 {
		timeoutMs = 120000
	}
	deadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
	for {
		row, err := m.getRun(ctx, id)
		if err != nil {
			return ActionResult{}, err
		}
		if row == nil {
			return failText("subagent not found: %s", id), nil
		}
		if row.EndedAt != nil {
			oc := m.outcomeFromRun(ctx, row)
			return ActionResult{Text: Format(&CallResult{Outcomes: []Outcome{oc}}), Failed: oc.Failed}, nil
		}
		if time.Now().After(deadline) || !time.Now().Before(deadline) {
			return ActionResult{Text: m.statusLine(row) + "\nwindow elapsed"}, nil
		}
		// 次の確認まで少し待つ。handle.done があればそちらも見る。
		// handle は毎周回引き直す（登録直後の窓・prune 後にも追随する）。
		wait := 100 * time.Millisecond
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
		if wait <= 0 {
			continue
		}
		var done <-chan struct{}
		if handle := m.handleFor(id); handle != nil {
			done = handle.done
		}
		timer := time.NewTimer(wait)
		select {
		case <-done:
			timer.Stop()
			continue
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ActionResult{}, ctx.Err()
		}
	}
}

// Stop は即時に停止を指示して stopping を返す（D2-11）。確定は executeChild 側が行う。
func (m *Manager) Stop(ctx context.Context, id string) (ActionResult, error) {
	row, err := m.getRun(ctx, id)
	if err != nil {
		return ActionResult{}, err
	}
	if row == nil {
		return failText("subagent not found: %s", id), nil
	}
	if row.EndedAt != nil {
		return ActionResult{Text: m.statusLine(row)}, nil
	}
	handle := m.handleFor(id)
	if handle != nil && handle.childTurnID != "" && m.runs != nil {
		if m.runs.Stop(handle.childTurnID) {
			return ActionResult{Text: fmt.Sprintf("[subagent] stopping · run %s", id)}, nil
		}
		// 既に停止指示済みの場合は false が返る。その場合は stopping を冪等に返す。
		select {
		case <-handle.done:
		default:
			handle.stopRequested.Store(true)
			return ActionResult{Text: fmt.Sprintf("[subagent] stopping · run %s", id)}, nil
		}
	}
	// handle が無い（登録直後の窓）場合はセッションから実行中ターンを引く。
	if m.runs != nil {
		if turnID, busy := m.runs.ActiveSession(row.ChildSessionID); busy {
			if m.runs.Stop(turnID) {
				return ActionResult{Text: fmt.Sprintf("[subagent] stopping · run %s", id)}, nil
			}
		}
	}
	return failText("subagent is not running: %s", id), nil
}

// StopByParentTurn は親ターンが起動した running の子 run をすべて止める。
//
// 非同期の子は RunManager の別 run として親の context から切り離されて動くため、
// 親ターンの停止だけでは伝播しない（R-SUB-9）。親ターンの停止・強制終了の直前に
// 呼び、止めた run 数を返す。子ターンの確定は executeChild が行う。
func (m *Manager) StopByParentTurn(ctx context.Context, parentTurnID string) int {
	if m.subagentRuns == nil || parentTurnID == "" {
		return 0
	}
	runs, err := m.subagentRuns.ListRunningByParentTurn(ctx, parentTurnID)
	if err != nil {
		m.logger.Warn("親ターンの子 run の取得に失敗しました",
			"turn_id", parentTurnID, "error", err)
		return 0
	}
	return m.stopRunRows(ctx, runs)
}

// StopRunning は親ターンに限らず実行中の子 run をすべて止める。
//
// 親ターンが終了した後も裏で動く非同期の子を、アプリ終了時に取りこぼさず止めるために使う。
func (m *Manager) StopRunning(ctx context.Context) int {
	if m.subagentRuns == nil {
		return 0
	}
	runs, err := m.subagentRuns.ListRunning(ctx)
	if err != nil {
		m.logger.Warn("実行中の子 run の取得に失敗しました", "error", err)
		return 0
	}
	return m.stopRunRows(ctx, runs)
}

// stopRunRows は running の行を、実行登録・子セッションの実行中ターン・孤立行の順で止める。
func (m *Manager) stopRunRows(ctx context.Context, rows []repository.Run) int {
	if m.runs == nil {
		return 0
	}
	stopped := 0
	for _, row := range rows {
		// Stop と同じ解決順: handle の子ターン、次に子セッションの実行中ターン。
		handle := m.handleFor(row.ID)
		if handle != nil && handle.childTurnID != "" {
			if m.runs.Stop(handle.childTurnID) {
				stopped++
			} else {
				// run 登録前の窓なら Start 後に起動側が止められるよう要求を残す。
				select {
				case <-handle.done:
				default:
					handle.stopRequested.Store(true)
				}
			}
			continue
		}
		if turnID, busy := m.runs.ActiveSession(row.ChildSessionID); busy {
			if m.runs.Stop(turnID) {
				stopped++
			}
			continue
		}
		// 実行登録に無い（別プロセスの run などの）行は、DB の running を中断として確定する。
		if oc, err := m.finalizeOrphanRun(ctx, row); err != nil {
			m.logger.Warn("停止対象の子 run の確定に失敗しました", "run_id", row.ID, "error", err)
		} else if oc {
			stopped++
		}
	}
	return stopped
}

// finalizeOrphanRun は実行登録に無い running の行を中断として確定する。
//
// 子ターンが既に終わっていれば、その状態から確定する（セッションを開ける場合のみ）。
// 開けないときは run の行だけを中断にする。確定したら true を返す。
func (m *Manager) finalizeOrphanRun(ctx context.Context, row repository.Run) (bool, error) {
	reason := "subagent interrupted"
	// 呼び出し元 ctx は停止要求や shutdown でキャンセル済みのことがあるが、
	// shutdown の期限は無期限に延ばさないよう短い上限を付ける。
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	childTurnID := derefStr(row.ChildTurnID)
	if m.sessions != nil {
		child, err := m.sessions.Open(finalizeCtx, row.ChildSessionID)
		if err == nil {
			// child_turn_id が未保存の旧行は、子セッションの running ターンから補う。
			if childTurnID == "" && m.turns != nil {
				turns, listErr := m.turns.ListBySession(finalizeCtx, row.ChildSessionID)
				if listErr != nil && !errors.Is(listErr, repository.ErrNotFound) {
					return false, listErr
				}
				for _, turn := range turns {
					if turn.Status == repository.TurnRunning {
						childTurnID = turn.ID
						break
					}
				}
			}
			if childTurnID != "" && m.turns != nil {
				turn, turnErr := m.turns.Get(finalizeCtx, childTurnID)
				if turnErr != nil && !errors.Is(turnErr, repository.ErrNotFound) {
					return false, turnErr
				}
				// 実行中のままなら、未完了のツール結果を補完して子ターンを error で確定する。
				if turnErr == nil && turn.Status == repository.TurnRunning {
					if err := child.Interrupt(finalizeCtx, turn.ID, reason); err != nil && !errors.Is(err, repository.ErrNotFound) {
						return false, err
					}
				}
			}
		}
	}
	if m.store == nil {
		return false, nil
	}
	if err := m.store.finish(finalizeCtx, row.ID, Outcome{
		RunID:           row.ID,
		ParentSessionID: row.ParentSessionID,
		ChildSessionID:  row.ChildSessionID,
		ChildTurnID:     childTurnID,
		Async:           row.Async,
		Status:          StatusInterrupted,
		Error:           reason,
		Failed:          true,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// Output は子の最終出力を返す（running 時はエラー）。
func (m *Manager) Output(ctx context.Context, id string, maxChars int) (ActionResult, error) {
	row, err := m.getRun(ctx, id)
	if err != nil {
		return ActionResult{}, err
	}
	if row == nil {
		return failText("subagent not found: %s", id), nil
	}
	if row.EndedAt == nil {
		return failText("subagent is running: %s", id), nil
	}
	oc := m.outcomeFromRun(ctx, row)
	// 切り詰めは registry の共通経路（一本化）に任せる。maxChars は受け口として残すが
	// ここでは使わない（全文が失われる二重切り詰めを避ける、レビュー指摘5）。
	_ = maxChars
	text := oc.Text
	if strings.TrimSpace(text) == "" {
		return ActionResult{Text: body(oc), Failed: true}, nil
	}
	return ActionResult{Text: text, Failed: oc.Failed}, nil
}

// getRun は run を1件引く。無ければ (nil, nil)。
func (m *Manager) getRun(ctx context.Context, id string) (*repository.Run, error) {
	row, err := m.store.runs.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("サブエージェント実行の取得に失敗しました: %w", err)
	}
	return row, nil
}

// statusLine は1件の status 行を作る（仕様書 §4.8.3 の例）。
//
// 例: sub_xxxxxxxx backend "調査" running 12.3s (3 calls)
//
//	sub_yyyyyyyy docs "レビュー" completed 42.3s $0.0123
func (m *Manager) statusLine(row *repository.Run) string {
	handle := m.handleFor(row.ID)
	name := runName(row)
	title := runTitle(row)
	status := string(row.Status)
	var elapsed time.Duration
	if row.EndedAt != nil {
		elapsed = row.EndedAt.Sub(row.StartedAt)
	} else {
		elapsed = time.Since(row.StartedAt)
	}
	head := fmt.Sprintf("%s %s %q %s %s", row.ID, name, title, status, formatSeconds(elapsed))
	if row.EndedAt == nil {
		if handle != nil {
			return head + fmt.Sprintf(" (%d calls)", handle.calls.Load())
		}
		return head
	}
	if row.CostUSD != nil {
		return head + fmt.Sprintf(" $%.4f", *row.CostUSD)
	}
	return head + " $ unknown"
}

// runName は status 行の先頭名（preset 優先、次に label）。
func runName(row *repository.Run) string {
	if row.Preset != nil && strings.TrimSpace(*row.Preset) != "" {
		return *row.Preset
	}
	if row.Label != nil && strings.TrimSpace(*row.Label) != "" {
		return *row.Label
	}
	return unnamedLabel
}

// runTitle は status 行の見出し（label 優先、次に preset、最後に task 先頭）。
func runTitle(row *repository.Run) string {
	if row.Label != nil && strings.TrimSpace(*row.Label) != "" {
		return *row.Label
	}
	if row.Preset != nil && strings.TrimSpace(*row.Preset) != "" {
		return *row.Preset
	}
	return truncateRunes(strings.Join(strings.Fields(row.Task), " "), titleTaskRunes)
}

// outcomeFromRun は DB 行（と handle キャッシュ）から Outcome を組み立てる。
func (m *Manager) outcomeFromRun(ctx context.Context, row *repository.Run) Outcome {
	if handle := m.handleFor(row.ID); handle != nil {
		select {
		case <-handle.done:
			return handle.outcome
		default:
		}
	}
	oc := Outcome{
		Status:         string(row.Status),
		RunID:          row.ID,
		Async:          row.Async,
		ChildSessionID: row.ChildSessionID,
		Calls:          row.Calls,
		Failed:         row.EndedAt != nil && string(row.Status) != "completed",
	}
	if row.Preset != nil {
		oc.Preset = *row.Preset
	}
	if row.Label != nil {
		oc.Label = *row.Label
	}
	if row.ChildTurnID != nil {
		oc.ChildTurnID = *row.ChildTurnID
	}
	if row.Error != nil {
		oc.Error = *row.Error
	}
	if row.CostUSD != nil {
		oc.CostUSD = *row.CostUSD
		oc.CostKnown = true
	}
	if row.EndedAt != nil {
		oc.Elapsed = row.EndedAt.Sub(row.StartedAt)
	} else {
		oc.Elapsed = time.Since(row.StartedAt)
	}
	// 本文は子 transcript の最終アシスタントメッセージから拾う。
	if child, err := m.sessions.Open(ctx, row.ChildSessionID); err == nil {
		if text := lastAssistantText(child.Messages()); text != "" {
			oc.Text = text
			if string(row.Status) != "completed" {
				oc.Partial = true
			}
		}
	}
	return oc
}

// Resume は子セッションに新しいターンを追加する（第2期計画書 §7.4）。
//
// 設定は子の保存済みスナップショットから解決し（D2-5）、親設定は複製し直さない。
// 実行中・放棄中の子は拒否する（D2-4）。
func (m *Manager) Resume(
	ctx context.Context, parent *session.Session, parentCfg *config.Config,
	parentTurnID, id, task string, async bool, maxChars int,
) (ActionResult, error) {
	row, err := m.getRun(ctx, id)
	if err != nil {
		return ActionResult{}, err
	}
	if row == nil {
		return failText("subagent not found: %s", id), nil
	}
	// 実行中チェック（D2-4）: 最新 run が running、または子セッションに running ターンがある。
	if string(row.Status) == string(repository.RunRunning) {
		return failText("subagent is running: %s", id), nil
	}
	if m.runs != nil {
		if _, busy := m.runs.ActiveSession(row.ChildSessionID); busy {
			return failText("subagent is running: %s", id), nil
		}
	}
	// DB 上の running ターン（放棄されたゾンビを含む）も拒否する。
	if running, err := m.childHasRunningTurn(ctx, row.ChildSessionID); err != nil {
		return ActionResult{}, err
	} else if running {
		return failText("subagent is running: %s", id), nil
	}
	// 登録簿に未完了の handle が残っていれば実行中とみなす。
	if h := m.handleFor(id); h != nil {
		select {
		case <-h.done:
		default:
			return failText("subagent is running: %s", id), nil
		}
	}
	// 同一子セッションの最新 run が running なら、旧 ID からでも拒否する。
	if latest, err := m.store.runs.ListRecentByParent(ctx, row.ParentSessionID, 20); err == nil {
		for i := range latest {
			if latest[i].ChildSessionID == row.ChildSessionID {
				if string(latest[i].Status) == string(repository.RunRunning) && latest[i].ID != id {
					return failText("subagent is running: %s", id), nil
				}
				break
			}
		}
	}
	// 新 run の handle（resume_async で作られたもの）も見る。
	for _, h := range m.allHandles() {
		if h.childSessionID == row.ChildSessionID {
			select {
			case <-h.done:
			default:
				return failText("subagent is running: %s", id), nil
			}
		}
	}

	// 子セッションを開く。
	child, err := m.sessions.Open(ctx, row.ChildSessionID)
	if err != nil {
		return failText("subagent session is not available: %s", id), nil
	}
	if child.Kind() != repository.KindSubagent {
		return failText("subagent session is not available: %s", id), nil
	}
	// 親セッションは行の parent_session_id から開き直す（プロンプト組み立て用）。
	parentSess, err := m.sessions.Open(ctx, row.ParentSessionID)
	if err != nil {
		parentSess = parent
	}

	// 設定は子のスナップショットから解決する（D2-5）。解決できなければエラー。
	if m.configResolver == nil {
		return failText("resume is not available"), nil
	}
	childCfg, err := m.configResolver(child)
	if err != nil || childCfg == nil {
		return failText("resolve subagent config for run %s", id), nil
	}
	// 子の上限（max_cost）は保存済みスナップショット側が既に持つ。
	// 実行時間上限はライブ getter 経由で subagent.max_duration_m を読む（D2-5）。

	task = strings.TrimSpace(task)
	if task == "" {
		return failText("task is required for resume"), nil
	}
	taskLimit := min(m.startup.TaskMaxChars, parentCfg.Subagent.TaskMaxChars)
	if utf8.RuneCountInString(task) > taskLimit {
		return failText("task exceeds %d characters", taskLimit), nil
	}
	// 新しい run 行のプリセット・ラベルは直前行から引き継ぐ。

	c := &call{
		parent:      parentSess,
		cfg:         parentCfg,
		turnID:      parentTurnID,
		stopTimeout: m.stopTimeout,
		total:       1,
	}
	if m.mcpTools != nil {
		c.mcp = m.mcpTools()
	}
	// 合算予算は呼び出し側親設定の枠を1タスクで使う（§7.4 手順7）。
	c.costLimit = parentCfg.Subagent.CallMaxCostUSD
	c.callsLimit = parentCfg.Subagent.MaxCallsPerCall
	prepared := preparedTask{
		task:     task,
		label:    derefStr(row.Label),
		preset:   derefStr(row.Preset),
		provider: child.Provider(),
		model:    child.Model(),
		title:    taskTitle(preparedTask{task: task, label: derefStr(row.Label), preset: derefStr(row.Preset)}),
	}
	outcome, handle, err := m.launchResume(ctx, c, child, childCfg, prepared, launchOptions{async: async})
	if err != nil {
		return failText("%s", err.Error()), nil
	}
	if async {
		return ActionResult{Text: fmt.Sprintf("[subagent] started · run %s · check with action \"status\"", outcome.RunID)}, nil
	}
	if handle != nil && handle.abandoned.Load() {
		return failText("subagent did not stop in time"), nil
	}
	return ActionResult{Text: Format(&CallResult{Outcomes: []Outcome{outcome}}), Failed: outcome.Failed}, nil
}

// childHasRunningTurn は子セッションに running ターンがあるかを返す。
//
// 放棄された子（did-not-stop）のターンは DB 上 running のまま残るため、
// これにより古いターンと新しいターンの同時実行を構造上防ぐ（計画書 §7.4 手順2）。
func (m *Manager) childHasRunningTurn(ctx context.Context, childSessionID string) (bool, error) {
	if m.turns == nil {
		// 判定できない場合は安全側に倒して拒否する（fail-open 防止、レビュー指摘5）。
		m.logger.Warn("子ターンの判定ができません（turns リポジトリ未配線）", "child_session_id", childSessionID)
		return true, nil
	}
	turns, err := m.turns.ListBySession(ctx, childSessionID)
	if err != nil {
		return false, fmt.Errorf("子ターンの取得に失敗しました: %w", err)
	}
	for _, turn := range turns {
		if turn.Status == repository.TurnRunning {
			return true, nil
		}
	}
	return false, nil
}

// providerOptionsFor は子の provider.Options を作る（resume 用の薄い共通化）。
func providerOptionsFor(m *Manager, cfg *config.Config, providerName, sessionID string) provider.Options {
	return provider.Options{
		SessionID:      sessionID,
		Logger:         m.logger,
		Retry:          retryPolicy(cfg),
		ModelProtocols: m.models.ModelProtocols(providerName),
	}
}

// derefStr は *string を空文字で安全に外す。
func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// allHandles は登録簿の全 handle を返す（resume の実行中判定用）。
func (m *Manager) allHandles() []*subagentHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*subagentHandle, 0, len(m.handles))
	for _, h := range m.handles {
		out = append(out, h)
	}
	return out
}
