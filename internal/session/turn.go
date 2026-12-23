package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// 中断時のツール結果。
const (
	// InterruptedToolResult は利用者の停止操作で未完了のツール呼び出しへ入れる結果（R-AGT-3）。
	InterruptedToolResult = "[interrupted by the user]"
	// interruptedByRestartToolResult はサーバ再起動で未完了のツール呼び出しへ入れる結果。
	interruptedByRestartToolResult = "[interrupted by the server restart]"

	// interruptedByRestart は起動時に running ターンを確定する理由。
	interruptedByRestart = "サーバ再起動により中断されました"
	// discardedResponseNotice は検証失敗で未保存の応答を捨てて error に格下げしたときの理由。
	discardedResponseNotice = "transcript 検証失敗のため未保存の応答を破棄しました"
	// msgTurnStartFailed はターン開始に失敗したときのエラー文の前置き。
	msgTurnStartFailed = "ターンを開始できませんでした"
	// startedTurnAbandonTimeout は開始失敗時に running の行を確定する期限。
	startedTurnAbandonTimeout = 10 * time.Second
)

// TitleMaxRunes はタイトルの上限文字数（R-SES-9）。自動生成と手動リネームで共有する。
const TitleMaxRunes = 80

// Usage は 1 ターン分の利用量（R-CST-1）。
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CacheWriteTokens int
	// ContextTokens は最後のモデル呼び出しの prompt_tokens + completion_tokens。
	// フッターに出す文脈サイズで、prompt_tokens の合算とは別に保存する（R-STS-4）。
	ContextTokens int
	// ContextWindow はモデルの文脈長。不明なら 0。
	ContextWindow int
	// LastPromptTokens と LastCachedTokens は最後のモデル呼び出しの入力と
	// キャッシュ読取。フッターのヒット率（cached / prompt）にだけ使う。
	LastPromptTokens int
	LastCachedTokens int
	// CostUSD は nil なら不明（UI は $? を出す）。
	CostUSD *float64
	// CostKnown は単価が判明しているか。
	CostKnown bool
}

// TurnResult はターン確定時の内容。
type TurnResult struct {
	Status repository.TurnStatus
	Error  string
	Usage  Usage
}

// StartTurn はターンを running で作成し、ユーザーメッセージを transcript と DB へ追記する。
//
// 一時セッション以外は restoreMu を取る（M1）。ターン行が running で
// DB に入るまで復元の押し出し選定と直列化し、選定後にターン開始された
// セッションを実行中と判定できず押し出してしまう競合を防ぐ。
// 一時セッションは保持件数の対象外のためロックしない。
func (s *Session) StartTurn(ctx context.Context, content transcript.Content) (*repository.Turn, error) {
	if s.manager != nil && !s.ephemeral {
		s.manager.restoreMu.Lock()
		defer s.manager.restoreMu.Unlock()
	}
	message := transcript.Message{Role: transcript.RoleUser, Content: content}
	if err := transcript.Validate([]transcript.Message{message}); err != nil {
		return nil, fmt.Errorf("ユーザーメッセージが不正です: %w", err)
	}

	seq, err := s.repos.Turns.NextSeq(ctx, s.id)
	if err != nil {
		return nil, err
	}
	id, err := newTurnID()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	turn := repository.Turn{
		ID:        id,
		SessionID: s.id,
		Seq:       seq,
		UserText:  content.Text(),
		Status:    repository.TurnRunning,
		CostKnown: true,
		StartedAt: now,
	}
	if err := s.repos.Turns.Create(ctx, turn); err != nil {
		return nil, err
	}

	// 作成後の失敗では running の行を残さない。残すとそのセッションは
	// 以後「ターンが実行中」として送信を受け付けなくなる。
	if err := s.ensureTitle(ctx, content.Text(), now); err != nil {
		return nil, s.abandonStartedTurn(turn.ID, err)
	}
	if _, err := s.Append(ctx, turn.ID, message); err != nil {
		return nil, s.abandonStartedTurn(turn.ID, err)
	}
	return &turn, nil
}

// abandonStartedTurn は開始に失敗した running のターンを error で確定する。
//
// ctx は既にキャンセルされていることがあるため、確定はキャンセルに影響されない
// 文脈と短い期限で行う。確定に失敗しても元のエラーを優先して返す。
func (s *Session) abandonStartedTurn(turnID string, cause error) error {
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), startedTurnAbandonTimeout)
	defer cancel()
	errorText := fmt.Sprintf("%s: %v", msgTurnStartFailed, cause)
	finish := buildTurnFinish(TurnResult{
		Status: repository.TurnError,
		Error:  errorText,
	}, errorText, time.Now())
	if _, err := s.repos.Turns.FinishIfRunning(finishCtx, turnID, finish); err != nil {
		s.logger.Warn("開始に失敗したターンの確定に失敗しました",
			"session_id", s.id, "turn_id", turnID, "error", err)
	}
	_ = s.repos.Sessions.Touch(finishCtx, s.id, time.Now())
	return cause
}

// FinishTurn はターンを確定し、利用量と更新日時を保存する。
//
// 確定前の Sync が検証失敗（ErrCorrupt）なら、不正になった位置以降の未保存末尾項目を
// 破棄して再同期する。それでも同期できない場合は、transcript 同期を迂回して
// DB のみでターンを終端する（最終防衛線）。
func (s *Session) FinishTurn(ctx context.Context, turnID string, result TurnResult) error {
	_, err := s.FinishTurnResult(ctx, turnID, result)
	return err
}

// FinishTurnResult はターンを確定し、格下げやフォールバック後のエラー文を含む
// 実際に確定した内容を返す。呼び出し側はこれで outcome のステータスとエラーを補正する。
func (s *Session) FinishTurnResult(
	ctx context.Context, turnID string, result TurnResult,
) (TurnResult, error) {
	if !result.Status.Valid() || result.Status == repository.TurnRunning {
		return result, fmt.Errorf("確定できないターンステータスです: %q", result.Status)
	}
	// 確定前に未保存の末尾項目を書き、外部編集を採用しておく。
	dropped := 0
	var syncErr error
	syncedMessages := 0
	if synced, err := s.Sync(ctx); err != nil {
		syncErr = err
		if errors.Is(err, transcript.ErrCorrupt) {
			// 検証失敗なら不正になった位置以降の未保存末尾項目を捨てて再同期する。
			// 同期済みの items に不正がある場合は、ディスク採用／last-good 復元をやり直す。
			dropped = s.discardInvalidPending()
			repaired := dropped > 0
			if !repaired {
				var itemsDropped int
				itemsDropped, repaired = s.prepareInvalidItemsRecovery()
				dropped += itemsDropped
			}
			if repaired {
				if retry, retryErr := s.Sync(ctx); retryErr == nil {
					syncErr = nil
					syncedMessages = retry.Messages
				} else {
					syncErr = errors.Join(err, retryErr)
				}
			}
		}
	} else {
		syncedMessages = synced.Messages
	}
	if syncErr != nil {
		itemsCount, pendingCount := s.pendingState()
		totalDropped := dropped + pendingCount
		result = downgradeReplied(result, totalDropped > 0)
		return s.finishTurnWithoutTranscript(
			ctx, turnID, result, syncErr, totalDropped, itemsCount,
		)
	}
	result = downgradeReplied(result, dropped > 0)

	now := time.Now()
	finish := buildTurnFinish(result, result.Error, now)
	err := db.WithTx(ctx, s.repos.DB, func(tx *sql.Tx) error {
		repos := s.repos.WithTx(tx)
		if err := repos.Turns.Finish(ctx, turnID, finish); err != nil {
			return err
		}
		if dropped > 0 {
			// 破棄した response の部分保存行が投影の末尾に残らないようにする。
			if err := repos.Messages.DeleteFromSeq(ctx, s.id, syncedMessages); err != nil {
				return err
			}
		}
		return repos.Sessions.Touch(ctx, s.id, now)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return result, fmt.Errorf("%w: ターン %s", ErrNotFound, turnID)
		}
		return result, fmt.Errorf("ターンの確定に失敗しました: %w", err)
	}
	return result, nil
}

// downgradeReplied は未保存項目を破棄したときに replied を error へ格下げする。
// 本文が欠けた完了扱いにしないため。
func downgradeReplied(result TurnResult, dropped bool) TurnResult {
	if !dropped || result.Status != repository.TurnReplied {
		return result
	}
	result.Status = repository.TurnError
	if result.Error == "" {
		result.Error = discardedResponseNotice
	} else {
		result.Error = result.Error + "（" + discardedResponseNotice + "）"
	}
	return result
}

// finishTurnWithoutTranscript は transcript 同期を迂回し、DB のみでターンを終端する。
// 元の同期エラーはターンのエラー文と戻り値の両方へ残し、メモリ上の pending を破棄する。
func (s *Session) finishTurnWithoutTranscript(
	ctx context.Context, turnID string, result TurnResult, syncErr error,
	totalDropped, itemsCount int,
) (TurnResult, error) {
	now := time.Now()
	errorText := fmt.Sprintf("transcript を同期できませんでした: %v", syncErr)
	if result.Error != "" {
		errorText = result.Error + "（" + errorText + "）"
	}
	effective := result
	effective.Error = errorText
	finish := buildTurnFinish(effective, errorText, now)
	updated := false
	var stored *repository.Turn
	err := db.WithTx(ctx, s.repos.DB, func(tx *sql.Tx) error {
		repos := s.repos.WithTx(tx)
		var finishErr error
		updated, finishErr = repos.Turns.FinishIfRunning(ctx, turnID, finish)
		if finishErr != nil {
			return finishErr
		}
		if !updated {
			// 行が無ければ ErrNotFound。既に確定済みなら上書きせず成功として扱う。
			var getErr error
			stored, getErr = repos.Turns.Get(ctx, turnID)
			return getErr
		}
		if totalDropped > 0 {
			if err := repos.Messages.DeleteFromSeq(ctx, s.id, itemsCount); err != nil {
				return err
			}
		}
		return repos.Sessions.Touch(ctx, s.id, now)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return result, errors.Join(syncErr, fmt.Errorf("%w: ターン %s", ErrNotFound, turnID))
		}
		// リポジトリ側で文脈付きに包まれているため、ここでは二重に包まない。
		return result, errors.Join(syncErr, err)
	}
	dropped := s.finishFallbackState()
	if updated {
		s.logger.Warn("transcript を同期できないため DB のみでターンを確定しました",
			"session_id", s.id, "turn_id", turnID, "updated", true,
			"dropped", dropped, "error", syncErr)
		return effective, nil
	}
	s.logger.Warn("transcript を同期できないため DB のみの確定を試みましたが、既に確定済みのため上書きしませんでした",
		"session_id", s.id, "turn_id", turnID, "updated", false,
		"dropped", dropped, "error", syncErr)
	if stored != nil {
		return turnResultFromTurn(*stored), nil
	}
	return result, nil
}

// turnResultFromTurn は確定済みの DB 行を TurnResult へ戻す。
func turnResultFromTurn(turn repository.Turn) TurnResult {
	result := TurnResult{
		Status: turn.Status,
		Usage: Usage{
			PromptTokens:     turn.PromptTokens,
			CompletionTokens: turn.CompletionTokens,
			CachedTokens:     turn.CachedTokens,
			CacheWriteTokens: turn.CacheWriteTokens,
			ContextTokens:    turn.ContextTokens,
			LastPromptTokens: turn.LastPromptTokens,
			LastCachedTokens: turn.LastCachedTokens,
			CostUSD:          turn.CostUSD,
			CostKnown:        turn.CostKnown,
		},
	}
	if turn.Error != nil {
		result.Error = *turn.Error
	}
	return result
}

// buildTurnFinish は確定時の書き込み値を組み立てる。
func buildTurnFinish(result TurnResult, errorText string, now time.Time) repository.TurnFinish {
	finish := repository.TurnFinish{
		Status:           result.Status,
		PromptTokens:     result.Usage.PromptTokens,
		CompletionTokens: result.Usage.CompletionTokens,
		CachedTokens:     result.Usage.CachedTokens,
		CacheWriteTokens: result.Usage.CacheWriteTokens,
		ContextTokens:    result.Usage.ContextTokens,
		ContextWindow:    result.Usage.ContextWindow,
		LastPromptTokens: result.Usage.LastPromptTokens,
		LastCachedTokens: result.Usage.LastCachedTokens,
		CostUSD:          result.Usage.CostUSD,
		CostKnown:        result.Usage.CostKnown,
		EndedAt:          now,
	}
	if errorText != "" {
		finish.Error = &errorText
	}
	return finish
}

// Interrupt は利用者の停止操作としてターンを中断する。
// 未完了のツール呼び出しに [interrupted by the user] を補完してから error で確定する（R-AGT-3）。
func (s *Session) Interrupt(ctx context.Context, turnID, reason string) error {
	return s.InterruptWithUsage(ctx, turnID, reason, Usage{})
}

// InterruptWithUsage は中断までに使った利用量を添えてターンを中断する（R-AGT-7）。
func (s *Session) InterruptWithUsage(ctx context.Context, turnID, reason string, usage Usage) error {
	_, err := s.interrupt(ctx, turnID, reason, InterruptedToolResult, usage)
	return err
}

// interrupt は未完了のツール呼び出しを result で補完し、ターンを error で確定する。
// 戻り値は補完したツール結果の件数。
func (s *Session) interrupt(
	ctx context.Context, turnID, reason, toolResult string, usage Usage,
) (int, error) {
	completed, completeErr := s.CompleteToolCalls(ctx, turnID, toolResult)
	if completeErr != nil && !errors.Is(completeErr, transcript.ErrCorrupt) {
		return completed, completeErr
	}
	// 検証失敗は FinishTurn 側で不正な pending を破棄して再同期するため、ここでは中断しない。
	if err := s.FinishTurn(ctx, turnID, TurnResult{
		Status: repository.TurnError, Error: reason, Usage: usage,
	}); err != nil {
		if completeErr != nil {
			return completed, errors.Join(completeErr, err)
		}
		return completed, err
	}
	return completed, nil
}

// CompleteToolCalls は未回答のツール呼び出しへ result を補完し、補完した件数を返す。
//
// 呼び出しと結果の間に [harness] ノートなどを挟むと、Responses は「結果が無い」と
// みなして 400 を返す。そのためノートを追記する前に必ず呼ぶ（R-AGT-3）。
func (s *Session) CompleteToolCalls(ctx context.Context, turnID, result string) (int, error) {
	// 外部編集を先に採用し、ツール呼び出しの対応を確定させる。
	if _, err := s.Sync(ctx); err != nil {
		return 0, err
	}
	missing := unansweredToolCalls(s.Messages())
	if len(missing) == 0 {
		return 0, nil
	}
	results := make([]transcript.Message, 0, len(missing))
	for _, id := range missing {
		results = append(results, transcript.Message{
			Role:       transcript.RoleTool,
			ToolCallID: id,
			Content:    transcript.TextContent(result),
		})
	}
	if _, err := s.Append(ctx, turnID, results...); err != nil {
		return 0, err
	}
	return len(missing), nil
}

// unansweredToolCalls は結果がまだ無いツール呼び出し ID を出現順に返す。
func unansweredToolCalls(messages []transcript.Message) []string {
	order := make([]string, 0)
	answered := make(map[string]struct{})
	for _, message := range messages {
		switch message.Role {
		case transcript.RoleAssistant:
			for _, call := range message.ToolCalls {
				order = append(order, call.ID)
			}
		case transcript.RoleTool:
			answered[message.ToolCallID] = struct{}{}
		}
	}
	missing := make([]string, 0, len(order))
	for _, id := range order {
		if _, ok := answered[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

// ensureTitle はタイトル未設定なら最初のユーザーメッセージから付与する。
func (s *Session) ensureTitle(ctx context.Context, userText string, now time.Time) error {
	if s.currentTitle() != "" {
		return nil
	}
	title := titleFromUserText(userText)
	if title == "" {
		return nil
	}
	applied, err := s.repos.Sessions.SetTitleIfEmpty(ctx, s.id, title, now)
	if err != nil {
		return err
	}
	if applied {
		s.mu.Lock()
		s.title = &title
		s.mu.Unlock()
		if s.onTitleChanged != nil {
			s.onTitleChanged(ChangedInfo{SessionID: s.id, Kind: s.kind, ParentID: s.parentID, Change: ChangedRenamed, Ephemeral: s.ephemeral})
		}
	}
	return nil
}

// currentTitle はタイトルを排他して読む。
func (s *Session) currentTitle() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return deref(s.title)
}

// titleFromUserText は最初のユーザーメッセージから先頭 TitleMaxRunes 文字のタイトルを作る。
// コンテキストブロック（<context>...</context>）はタイトルに含めない。
func titleFromUserText(userText string) string {
	if _, after, ok := strings.CutLast(userText, "</context>"); ok {
		userText = after
	}
	userText = strings.TrimSpace(userText)
	if userText == "" {
		return ""
	}
	if index := strings.IndexAny(userText, "\r\n"); index >= 0 {
		userText = userText[:index]
	}
	userText = strings.TrimSpace(userText)
	runes := []rune(userText)
	if len(runes) > TitleMaxRunes {
		runes = runes[:TitleMaxRunes]
	}
	return strings.TrimSpace(string(runes))
}
