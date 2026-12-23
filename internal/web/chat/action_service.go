package chat

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"uuid"

	"freeman/internal/apperr"
	"freeman/internal/provider"
	"freeman/internal/reasoning"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/trace"
	"freeman/internal/transcript"
)

// ActionRunStarted はアクション開始の応答。画面用のターン購読情報も含む。
type ActionRunStarted struct {
	Run       *repository.ActionRun
	SessionID string
	TurnID    string
	Token     string
	Seq       int
}

// StartActionRun は親セッションとは独立したセッションで固定アクションを開始する。
// parentID が空の場合は TOP ページからの実行として親セッションを持たない（セッション作成は不可）。
func (s *Service) StartActionRun(ctx context.Context, parentID string, request ActionRequest) (*ActionRunStarted, error) {
	var parent *session.Session
	if parentID != "" {
		if err := s.requireVisibleSession(ctx, parentID); err != nil {
			return nil, err
		}
		opened, err := s.sessions.Open(ctx, parentID)
		if err != nil {
			return nil, sessionError(err)
		}
		if opened.Ephemeral() || opened.Kind() == repository.KindSubagent {
			return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
		}
		parent = opened
	} else if strings.TrimSpace(request.Action) == ActionSessionCreate {
		return nil, actionValidation("この画面ではセッションを作成できません。")
	}
	parentCWD := ""
	if parent != nil {
		parentCWD = parent.CWD()
	}
	prepared, err := PrepareAction(ctx, parentCWD, request)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(prepared.Prompt) != "" && !s.runs.Available("") {
		return nil, apperr.New(apperr.KindRunLimit, "同時実行数の上限に達しています。", nil)
	}

	providerName, modelName, effort, err := s.resolveActionModelAndEffort(parent, request.ModelIndex, request.ReasoningEffort)
	if err != nil {
		return nil, err
	}

	var initial []transcript.Message
	forkedFromID := ""
	if parent != nil && prepared.ID == ActionSessionCreate && prepared.Inherit == "summary" {
		summary := prepared.HandoffSummary
		if summary == "" {
			summary, err = s.summarizeForHandoff(ctx, parent, providerName, modelName, effort)
			if err != nil {
				return nil, err
			}
		}
		initial, err = session.SummaryHandoffMessages(summary)
		if err != nil {
			return nil, actionValidation(err.Error(), err)
		}
		forkedFromID = parent.ID()
	}

	// ここまで（要約の生成を含む）はリクエストのコンテキストで動かし、画面の切断・キャンセルで中断できる。
	// 以降はセッション作成とターン開始の不可分な処理なので、中断すると孤児を残すため切り離す。
	ctx = context.WithoutCancel(ctx)

	createTitle := prepared.SessionTitle
	if prepared.Ephemeral {
		createTitle = prepared.Title
	} else if parent != nil && prepared.ID == ActionSessionCreate && createTitle == "" {
		createTitle = defaultForkTitle(parent.Title(), prepared.Inherit)
	}
	createInput := session.CreateInput{
		CWD:             prepared.CWD,
		Provider:        providerName,
		Model:           modelName,
		Title:           createTitle,
		Ephemeral:       prepared.Ephemeral,
		InitialMessages: initial,
		ForkedFromID:    forkedFromID,
	}
	parentSessionID := ""
	if parent != nil {
		createInput.Snapshot = parent.Snapshot()
		parentSessionID = parent.ID()
	}
	created, err := s.sessions.Create(ctx, createInput)
	if err != nil {
		return nil, fmt.Errorf("アクションセッションの作成に失敗しました: %w", err)
	}
	if effort != "" {
		if err := created.SetReasoningEffort(ctx, effort); err != nil {
			if prepared.Ephemeral {
				s.trashFailedActionSession(created.ID())
			}
			return nil, fmt.Errorf("アクションセッションの Thinking Level 設定に失敗しました: %w", err)
		}
	}
	// TOP 経路には親セッションのスコープが無いため、ID は衝突しないよう UUID 全体を使う。
	run := &repository.ActionRun{
		ID:                 "act_" + strings.ReplaceAll(uuid.NewV4().String(), "-", ""),
		ParentSessionID:    parentSessionID,
		EphemeralSessionID: created.ID(),
		Action:             prepared.ID,
		Title:              prepared.Title,
		Status:             repository.ActionRunRunning,
		ParamsJSON:         prepared.ParamsJSON,
		CostKnown:          true,
		CreatedAt:          time.Now(),
	}
	if err := s.repos.ActionRuns.Create(ctx, *run); err != nil {
		if prepared.Ephemeral {
			s.trashFailedActionSession(created.ID())
		}
		return nil, err
	}
	// レコード作成後の失敗でも一時セッションを残さない。
	startedOK := false
	defer func() {
		if !startedOK && prepared.Ephemeral {
			s.clearDeleteRequest(created.ID())
			s.trashFailedActionSession(created.ID())
		}
	}()

	if prepared.Ephemeral {
		// RunManager は開始直後に終了しうるため、削除予約は start より先に立てる。
		s.RequestSessionDelete(created.ID())
	}
	instruction := prepared.Prompt
	if strings.TrimSpace(instruction) != "" {
		turnCtx := context.WithoutCancel(ctx)
		started, err := s.startWithAttachments(turnCtx, created.ID(), instruction, nil, true)
		if err != nil {
			// 開始失敗時のロールバック記録は要求が中止されても残す必要があるため、
			// キャンセルを継承しない。
			_ = s.finishActionRun(context.Background(), run.ID, repository.ActionRunFailed, "", err.Error(), nil)
			return nil, fmt.Errorf("アクションを開始できませんでした: %w", err)
		}
		if err := s.repos.ActionRuns.SetTurnID(ctx, run.ID, started.Turn.ID); err != nil && !errors.Is(err, repository.ErrNotFound) {
			// 終了処理が先に確定した場合は ErrNotFound。それ以外は後続の終了処理で再試行する。
			s.logger.Warn("アクション実行へターン ID を保存できませんでした", "run_id", run.ID, "error", err)
		}
		run.TurnID = started.Turn.ID
		startedOK = true
		return &ActionRunStarted{Run: run, SessionID: created.ID(), TurnID: started.Turn.ID,
			Token: started.Token, Seq: started.Turn.Seq}, nil
	}

	// 最初の指示が無い session.create は空の永続セッションだけを作る。
	// 完了記録は要求の成否確定に必要で、要求が中止されても書き切るため分離する。
	if err := s.finishActionRun(context.Background(), run.ID, repository.ActionRunCompleted, "新しいセッションを作成しました。", "", nil); err != nil {
		return nil, err
	}
	startedOK = true
	return &ActionRunStarted{Run: run, SessionID: created.ID()}, nil
}

const (
	handoffSummaryTimeout         = 60 * time.Second
	handoffSummaryMaxMessageRunes = 1200
	handoffSummaryMaxToolRunes    = 400
	handoffSummaryMaxHistoryRunes = 16000
	handoffSummarySystemPrompt    = "You are an assistant that writes a handoff summary of conversation history. So that the next session can continue the work as-is, summarize the purpose, what was decided, files and commands changed, unresolved items, and next tasks in concise bullet points in Japanese. Do not write a preface or greeting."
)

// summarizeForHandoff は会話履歴全体を LLM で要約する。
// 要約対象の履歴が空ならエラーを返す。LLM 失敗時はフォールバックせずエラーを返す。
func (s *Service) summarizeForHandoff(
	ctx context.Context, parent *session.Session, providerName, modelName, effort string,
) (string, error) {
	source, err := session.SummarySourceMessages(ctx, parent)
	if err != nil {
		return "", actionValidation(err.Error(), err)
	}
	if len(source) == 0 {
		return "", actionValidation("要約できる会話履歴がありません。")
	}
	historyText := formatHistoryForSummary(source)
	if strings.TrimSpace(historyText) == "" {
		return "", actionValidation("要約できる会話履歴がありません。")
	}

	s.mu.RLock()
	cfg := s.cfg
	profile, ok := cfg.Providers[providerName]
	s.mu.RUnlock()
	if !ok {
		return "", apperr.New(apperr.KindValidation, fmt.Sprintf("プロファイルが見つかりません: %s", providerName), nil)
	}
	retry := &provider.RetryPolicy{
		RequestMaxRetries: cfg.Agent.RequestMaxRetries,
		StreamMaxRetries:  cfg.Agent.StreamMaxRetries,
		IdleTimeout:       time.Duration(cfg.Agent.StreamIdleTimeoutMS) * time.Millisecond,
	}
	client, err := provider.NewClient(providerName, profile, provider.Options{
		SessionID:      parent.ID(),
		Logger:         s.logger,
		Retry:          retry,
		ModelProtocols: s.models.ModelProtocols(providerName),
	})
	if err != nil {
		return "", fmt.Errorf("要約用クライアントの初期化に失敗しました: %w", err)
	}

	sumCtx, cancel := context.WithTimeout(ctx, handoffSummaryTimeout)
	defer cancel()
	req := provider.Request{
		Model:  modelName,
		System: handoffSummarySystemPrompt,
		Messages: []transcript.Message{
			{
				Role:    transcript.RoleUser,
				Content: transcript.TextContent("Summarize the entire conversation history below for handoff.\n\n" + historyText),
			},
		},
		ReasoningEffort: effort,
	}
	events, err := client.Stream(sumCtx, req)
	if err != nil {
		return "", fmt.Errorf("引き継ぎ要約の生成に失敗しました: %w", err)
	}
	var text strings.Builder
	for ev := range events {
		switch ev.Kind {
		case provider.EventSnapshot:
			text.Reset()
			text.WriteString(ev.Text)
		case provider.EventDelta:
			text.WriteString(ev.Text)
		case provider.EventDone:
			final := strings.TrimSpace(ev.Text)
			if final == "" {
				final = strings.TrimSpace(text.String())
			}
			if final == "" {
				return "", errors.New("引き継ぎ要約が空でした。")
			}
			return final, nil
		case provider.EventError:
			return "", fmt.Errorf("引き継ぎ要約の生成に失敗しました: %w", ev.Err)
		}
	}
	final := strings.TrimSpace(text.String())
	if final == "" {
		return "", errors.New("引き継ぎ要約の生成が途中で終了しました。")
	}
	return final, nil
}

// formatHistoryForSummary は要約対象の履歴を長さ上限付きのテキストに整形する。
// 内部ノートは除外するが、前セッションからの引き継ぎ要約は [summary] として含める。
func formatHistoryForSummary(messages []transcript.Message) string {
	var b strings.Builder
	for _, msg := range messages {
		if transcript.IsHandoffSummary(msg) {
			body := strings.TrimSpace(strings.TrimPrefix(msg.Content.Text(), transcript.HandoffSummaryPrefix))
			if body != "" {
				// 引き継ぎ要約はすでに要約済みなので個別の切り詰めはせず、全体上限だけで抑える。
				fmt.Fprintf(&b, "[summary]\n%s\n\n", body)
			}
			continue
		}
		if transcript.IsNote(msg) {
			continue
		}
		text := strings.TrimSpace(msg.Content.Text())
		switch msg.Role {
		case transcript.RoleUser:
			if text == "" {
				continue
			}
			fmt.Fprintf(&b, "[user]\n%s\n\n", truncateRunes(text, handoffSummaryMaxMessageRunes))
		case transcript.RoleAssistant:
			if text != "" {
				fmt.Fprintf(&b, "[assistant]\n%s\n\n", truncateRunes(text, handoffSummaryMaxMessageRunes))
			}
			for _, tc := range msg.ToolCalls {
				fmt.Fprintf(&b, "[tool_call] %s\n", tc.Function.Name)
			}
			if len(msg.ToolCalls) > 0 {
				b.WriteByte('\n')
			}
		case transcript.RoleTool:
			if text == "" {
				continue
			}
			fmt.Fprintf(&b, "[tool_result]\n%s\n\n", truncateRunes(text, handoffSummaryMaxToolRunes))
		}
	}
	return truncateRunes(strings.TrimSpace(b.String()), handoffSummaryMaxHistoryRunes)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

// defaultForkTitle はタイトル未指定の session.create で使う既定タイトルを返す。
// 履歴を引き継ぐ場合は親タイトルに「 (分岐)」を付け、引き継がない場合は空（自動命名）にする。
func defaultForkTitle(parentTitle, inherit string) string {
	if inherit != "summary" {
		return ""
	}
	base := strings.TrimSpace(parentTitle)
	if base == "" {
		return ""
	}
	const suffix = " (分岐)"
	maxBase := session.TitleMaxRunes - utf8.RuneCountInString(suffix)
	runes := []rune(base)
	if len(runes) > maxBase {
		runes = runes[:maxBase]
	}
	return string(runes) + suffix
}

// resolveActionModelAndEffort はアクションで使うプロバイダ・モデルと Thinking Level を解決・検証する。
// 未指定時は親セッションの設定を引き継ぎ、新モデルが非対応なら auto へ寄せる。
func (s *Service) resolveActionModelAndEffort(
	parent *session.Session, modelIndex *int, requestedEffort string,
) (providerName, modelName, effort string, err error) {
	if parent != nil {
		providerName, modelName = parent.Provider(), parent.Model()
	} else {
		selection := s.DefaultSelection()
		providerName, modelName = selection.Provider, selection.Model
	}
	if modelIndex != nil {
		options := s.SessionModelOptions(providerName, modelName)
		if *modelIndex < 0 || *modelIndex >= len(options) {
			return "", "", "", apperrKey(apperr.KindValidation, "session.error.model_not_available", msgModelNotAvailable, nil)
		}
		providerName = options[*modelIndex].Provider
		modelName = options[*modelIndex].Model.ID
		if modelName == "" {
			return "", "", "", apperrKey(apperr.KindValidation, "session.error.model_not_configured", msgModelNotConfigured, nil)
		}
	}
	modelInfo := s.modelInfo(providerName, modelName)
	trimmedEffort := strings.ToLower(strings.TrimSpace(requestedEffort))
	if trimmedEffort != "" {
		if !reasoning.Valid(trimmedEffort) {
			return "", "", "", apperrKey(apperr.KindValidation, "session.error.reasoning_invalid", msgInvalidReasoningEffort, nil)
		}
		if !ReasoningEffortAllowed(modelInfo, trimmedEffort) {
			return "", "", "", apperrKey(apperr.KindValidation, "session.error.reasoning_not_supported", msgReasoningNotSupported, nil)
		}
		return providerName, modelName, trimmedEffort, nil
	}
	baseEffort := ""
	if parent != nil {
		baseEffort = s.SessionReasoningEffort(parent)
	} else {
		baseEffort = s.DefaultReasoningEffort()
	}
	baseEffort = strings.ToLower(strings.TrimSpace(baseEffort))
	if baseEffort != "" {
		if ReasoningEffortAllowed(modelInfo, baseEffort) {
			return providerName, modelName, baseEffort, nil
		}
		return providerName, modelName, "auto", nil
	}
	return providerName, modelName, "", nil
}

// GetActionRun は親セッションに属する実行だけを返す。
func (s *Service) GetActionRun(ctx context.Context, parentID, runID string) (*repository.ActionRun, error) {
	parent, err := s.repos.Sessions.Get(ctx, parentID)
	if err != nil || parent.DeletedAt != nil || parent.Ephemeral || parent.Kind == repository.KindSubagent {
		return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
	}
	run, err := s.repos.ActionRuns.GetForParent(ctx, parentID, runID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, apperr.New(apperr.KindNotFound, "アクション実行が見つかりません。", err)
	}
	return run, err
}

// GetTopActionRun は TOP ページから開始した親セッションを持たない実行だけを返す。
//
// TOP 実行の一時セッションはターン終了後にゴミ箱へ移されるが、その間も action_runs 行は
// 残るため結果を返す（チャット側の GetActionRun と同じく、ゴミ箱の猶予中は結果を読める）。
// 一時セッションが物理削除されると action_runs 行も ON DELETE CASCADE で消え、ErrNotFound になる。
func (s *Service) GetTopActionRun(ctx context.Context, runID string) (*repository.ActionRun, error) {
	run, err := s.repos.ActionRuns.Get(ctx, runID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && run.ParentSessionID != "") {
		return nil, apperr.New(apperr.KindNotFound, "アクション実行が見つかりません。", err)
	}
	return run, err
}

// trashFailedActionSession は開始に失敗した一時セッションを即座にゴミ箱へ移す。
//
// 巻き戻しは要求が中止されても完了させる必要があるため、呼び出し元のキャンセルを継承せず、
// 上限付きの独立した文脈で行う。
func (s *Service) trashFailedActionSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := s.sessions.Trash(ctx, sessionID); err != nil && !errors.Is(err, session.ErrNotFound) && !errors.Is(err, session.ErrTrashed) {
		s.logger.Warn("開始に失敗した一時セッションの削除に失敗しました", "session_id", sessionID, "error", err)
	}
}

// finishActionRunForSession はアクション実行の結果を写し取る。
// 戻り値は追記キューを抑制するかを表す。結果保存に失敗しても削除予約は消さず、
// attemptRequestedDelete のリトライと次回起動の回収で再試行する。
//
// ターン終了通知のコールバックや再試行 goroutine から呼ばれ、要求の文脈を持たない。
// 結果の写し取りは通知と独立して完了させるため、分離した文脈（取得はプロセス寿命、
// 書き込み系は 30 秒上限）を使う。
func (s *Service) finishActionRunForSession(sessionID string) bool {
	record, err := s.repos.Sessions.Get(context.Background(), sessionID)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run, err := s.repos.ActionRuns.GetBySessionID(ctx, sessionID)
	if errors.Is(err, repository.ErrNotFound) {
		// 属性だけを持つ一時セッションでも追記キューは起動しない。
		return record.Ephemeral
	}
	if err != nil {
		s.logger.Warn("アクション実行の取得に失敗しました", "session_id", sessionID, "error", err)
		return record.Ephemeral
	}
	if run.Status == repository.ActionRunRunning {
		// session.create の永続セッションも結果は確定する。戻り値だけを一時性の判定に使い、
		// 永続セッションの追記キューは従来どおり起動させる。
		if err := s.finishActionRunForRecord(ctx, run); err != nil {
			s.logger.Warn("アクション結果の保存に失敗しました", "run_id", run.ID, "error", err)
		}
	}
	return record.Ephemeral
}

// finishActionRunForRecord は確定済みターンから結果を写し取る。
func (s *Service) finishActionRunForRecord(ctx context.Context, run *repository.ActionRun) error {
	if run.TurnID == "" {
		// 開始直後の終了通知が SetTurnID より先に走った場合でも、後から関連付けを復元できる。
		turns, err := s.repos.Turns.ListBySession(ctx, run.EphemeralSessionID)
		if err != nil {
			return err
		}
		if len(turns) == 1 {
			run.TurnID = turns[0].ID
			if err := s.repos.ActionRuns.SetTurnID(ctx, run.ID, run.TurnID); err != nil {
				return err
			}
		}
	}
	if run.Action == ActionSessionCreate && run.TurnID == "" {
		// 指示なしの作成は StartActionRun が完了済みにするため、ここには来ない。
		return nil
	}
	turnID := run.TurnID
	if turnID == "" {
		turns, err := s.repos.Turns.ListBySession(ctx, run.EphemeralSessionID)
		if err != nil {
			return err
		}
		if len(turns) == 0 {
			return errors.New("アクションのターンが見つかりません")
		}
		turnID = turns[len(turns)-1].ID
	}
	turn, err := s.repos.Turns.Get(ctx, turnID)
	if err != nil {
		return err
	}
	if turn.Status == repository.TurnRunning {
		return errors.New("アクションのターンはまだ実行中です")
	}
	messages, err := s.repos.Messages.ListBySession(ctx, run.EphemeralSessionID)
	if err != nil {
		return err
	}
	status := repository.ActionRunCompleted
	if turn.Status == repository.TurnError {
		status = repository.ActionRunFailed
		if turn.Error != nil && *turn.Error == "利用者が停止しました" {
			status = repository.ActionRunStopped
		}
	} else if strings.HasPrefix(string(turn.Status), "stopped_") {
		status = repository.ActionRunStopped
	}
	errorText := ""
	if turn.Error != nil {
		errorText = *turn.Error
	}
	return s.finishActionRun(ctx, run.ID, status, lastAssistantText(messages), errorText, turn)
}

// finishActionRun は実行レコードを確定する。turn が nil の場合は開始失敗などターン外の結果。
func (s *Service) finishActionRun(
	ctx context.Context, runID, status, resultText, errorText string, turn *repository.Turn,
) error {
	finish := repository.ActionRunFinish{Status: status, ResultText: resultText, ErrorText: errorText,
		CostKnown: true, EndedAt: time.Now()}
	if turn != nil {
		finish.PromptTokens = turn.PromptTokens
		finish.CompletionTokens = turn.CompletionTokens
		finish.CostUSD = turn.CostUSD
		finish.CostKnown = turn.CostKnown
		if turn.EndedAt != nil {
			finish.EndedAt = *turn.EndedAt
		}
	}
	return s.repos.ActionRuns.Finish(ctx, runID, finish)
}

// SweepActionRuns は異常終了後に残ったアクション実行を起動時に回収する。
// 永続セッションの session.create も結果だけ確定し、一時セッションだけゴミ箱へ移す。
// 返り値はゴミ箱へ移した一時セッション数。
func (s *Service) SweepActionRuns(ctx context.Context) (int, error) {
	runs, err := s.repos.ActionRuns.ListRunning(ctx)
	if err != nil {
		return 0, err
	}
	running, err := s.repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		return 0, err
	}
	active := make(map[string]struct{}, len(running))
	for _, turn := range running {
		active[turn.SessionID] = struct{}{}
	}
	// running レコードが無くても、属性だけが残った一時セッションは回収する。
	records, err := s.repos.Sessions.List(ctx, repository.ListOptions{EphemeralOnly: true, IncludeTrashed: true})
	if err != nil {
		return 0, err
	}
	candidates := make(map[string]*repository.ActionRun, len(runs)+len(records))
	for i := range runs {
		run := &runs[i]
		candidates[run.EphemeralSessionID] = run
	}
	for _, record := range records {
		if _, ok := candidates[record.ID]; !ok {
			candidates[record.ID] = nil
		}
	}
	sessionIDs := make([]string, 0, len(candidates))
	for sessionID := range candidates {
		sessionIDs = append(sessionIDs, sessionID)
	}
	slices.Sort(sessionIDs)

	swept := 0
	for _, sessionID := range sessionIDs {
		record, err := s.repos.Sessions.Get(ctx, sessionID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				continue
			}
			return swept, err
		}
		run := candidates[sessionID]
		if record.Ephemeral && record.DeletedAt != nil {
			// Trash が先に完了している場合は、turn の有無に関係なく running を残さない。
			if run != nil {
				reason := "アクション実行は終了済みです"
				if finishErr := s.finishActionRun(ctx, run.ID, repository.ActionRunFailed, run.ResultText, reason, nil); finishErr != nil {
					s.logger.Warn("ゴミ箱済みアクション実行の確定に失敗しました", "run_id", run.ID, "error", finishErr)
				}
			}
			continue
		}
		if _, ok := active[sessionID]; ok {
			// 本当に実行中なら結果もセッションも確定しない。次回起動まで待つ。
			continue
		}
		if run != nil {
			// RecoverRunning 済みのターンから、通常の終了処理と同じ結果・利用量を写し取る。
			if finishErr := s.finishActionRunForRecord(ctx, run); finishErr != nil {
				s.logger.Warn("残留アクション実行の確定に失敗しました", "run_id", run.ID, "error", finishErr)
				// 結果を保存できないまま一時セッションを消すと復旧不能になるため、今回は残す。
				continue
			}
		}
		if !record.Ephemeral {
			continue
		}
		entry := struct {
			Type      string `json:"type"`
			At        string `json:"at"`
			SessionID string `json:"session_id"`
			Action    string `json:"action"`
			Reason    string `json:"reason"`
		}{Type: trace.TypeRecovery, At: time.Now().UTC().Format(time.RFC3339Nano),
			SessionID: record.ID, Action: "ephemeral_session_swept", Reason: "プロセス終了後に残った一時セッション"}
		if traceErr := trace.Append(sessionTracePath(s.sessions.SessionDir(record.ID)), entry); traceErr != nil {
			s.logger.Warn("一時セッションの回収トレースに失敗しました", "session_id", record.ID, "error", traceErr)
		}
		if _, err := s.sessions.Trash(ctx, record.ID); err != nil && !errors.Is(err, session.ErrNotFound) && !errors.Is(err, session.ErrTrashed) {
			// 次回起動で再試行できるよう、削除済みにせず残す。
			s.logger.Warn("残留一時セッションの削除に失敗しました", "session_id", record.ID, "error", err)
			continue
		}
		swept++
		s.logger.Warn("残留一時セッションをゴミ箱へ移しました", "session_id", record.ID)
	}
	return swept, nil
}

// sessionTracePath はセッションの trace.jsonl パスを返す。
func sessionTracePath(sessionDir string) string {
	return filepath.Join(sessionDir, trace.FileName)
}
