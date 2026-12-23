package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// ハーネスノートの文面。
const (
	// corruptNotePrefix は破損復元の通知。
	corruptNotePrefix = "[harness] transcript.json が破損していたため、直前の正常版に復元しました"
	// missingNote は transcript 消失の通知。
	missingNote = "[harness] transcript.json が見つからなかったため、直前の正常版に復元しました。"
)

// SyncResult は 1 回の同期で起きたことを表す。
type SyncResult struct {
	// Adopted は妥当な外部編集を採用したか。
	Adopted bool
	// Recovered は破損・消失から復元したか。
	Recovered bool
	// Notified は [harness] 通知を 1 回追記したか。
	Notified bool
	// Messages は同期後の transcript の項目数。
	Messages int
}

// Queue はメッセージをメモリ上にだけ追記する。ファイルと DB へは Sync で書く。
func (s *Session) Queue(turnID string, messages ...transcript.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range messages {
		s.pending = append(s.pending, pendingMessage{message: message, turnID: turnID})
	}
}

// Append はメッセージを追記して同期する。追記の直前にも外部編集を検出する（R-AGT-5）。
func (s *Session) Append(ctx context.Context, turnID string, messages ...transcript.Message) (*SyncResult, error) {
	s.Queue(turnID, messages...)
	return s.Sync(ctx)
}

// discardInvalidPending は検証に失敗した未保存の末尾項目を、最初に不正になる位置から
// 末尾まで捨て、落とした件数を返す。同期済みの items に不正がある場合や、全て妥当な場合は
// 何も捨てず 0 を返す（items 内の不正は prepareInvalidItemsRecovery とフォールバックに委ねる）。
//
// 呼び出しはターンを終端する直前（FinishTurn）に限る。実行中の Append / Sync からは呼ばない。
func (s *Session) discardInvalidPending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return 0
	}
	all := make([]transcript.Message, 0, len(s.items)+len(s.pending))
	all = append(all, s.items...)
	all = append(all, s.pendingMessages()...)
	index, err := firstInvalidMessage(all)
	if index < 0 {
		return 0
	}
	if index < len(s.items) {
		s.logger.Warn("同期済みの transcript が不正なため未保存末尾項目は破棄しません",
			"session_id", s.id, "error", err)
		return 0
	}
	// 不正より前の妥当な部分が未回答のツール呼び出しで終わる場合、その呼び出し元の
	// assistant も一緒に落とす（Responses に未回答の function_call を残さない）。
	cut := unansweredTailStart(all[:index])
	if cut < index {
		index = cut
	}
	if index < len(s.items) {
		s.logger.Warn("未回答のツール呼び出しが同期済みの範囲に残るため未保存末尾項目は破棄しません",
			"session_id", s.id, "error", err)
		return 0
	}
	// 不正な assistant メッセージの後ろにある tool 結果・ハーネスノートも連れて落とす。
	// 単体で落とすと「未定義の呼び出しへの tool 結果」で再び不正になるため。
	dropFrom := index - len(s.items)
	dropped := len(s.pending) - dropFrom
	s.pending = s.pending[:dropFrom]
	// 破棄した assistant の部分保存行が DB に残らないよう、再同期で投影を作り直す。
	s.projectionDirty = true
	s.logger.Warn("検証に失敗した未保存末尾項目を破棄しました",
		"session_id", s.id, "dropped", dropped, "error", err)
	return dropped
}

// unansweredTailStart は messages の末尾側に未回答のツール呼び出しを残さないための
// 切り捨て開始位置を返す。未回答が無ければ len(messages) を返す。
func unansweredTailStart(messages []transcript.Message) int {
	missing := unansweredToolCalls(messages)
	if len(missing) == 0 {
		return len(messages)
	}
	missingSet := make(map[string]struct{}, len(missing))
	for _, id := range missing {
		missingSet[id] = struct{}{}
	}
	for index, message := range messages {
		if message.Role != transcript.RoleAssistant {
			continue
		}
		for _, call := range message.ToolCalls {
			if _, ok := missingSet[call.ID]; ok {
				return index
			}
		}
	}
	return len(messages)
}

// firstInvalidMessage は messages を先頭から検証し、最初に不正になる位置（0 始まり）を返す。
// 全て妥当なら -1 を返す。先頭に不正が現れた後は末尾を足しても妥当に戻らないため二分探索する。
func firstInvalidMessage(messages []transcript.Message) (int, error) {
	if err := transcript.Validate(messages); err == nil {
		return -1, nil
	}
	low, high := 1, len(messages)
	for low < high {
		mid := (low + high) / 2
		if err := transcript.Validate(messages[:mid]); err != nil {
			high = mid
		} else {
			low = mid + 1
		}
	}
	return low - 1, transcript.Validate(messages[:low])
}

// prepareInvalidItemsRecovery はメモリ上の同期済み内容が不正な場合に、未保存末尾項目を
// 破棄してハッシュを無効化し、次の Sync でディスクの妥当な内容の採用または last-good からの
// 復元をやり直させる。items が妥当なら何もせず false を返す。
func (s *Session) prepareInvalidItemsRecovery() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index, err := firstInvalidMessage(s.items)
	if index < 0 {
		return 0, false
	}
	dropped := len(s.pending)
	s.pending = nil
	// ディスク上の hash と一致させないことで外部編集採用／破損復元の経路へ入れる。
	s.hash = ""
	s.projectionDirty = true
	s.logger.Warn("同期済みの transcript が不正なためディスクから再同期します",
		"session_id", s.id, "dropped", dropped, "error", err)
	return dropped, true
}

// pendingState は同期済み項目数と未保存末尾項目数を返す。
func (s *Session) pendingState() (items, pending int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items), len(s.pending)
}

// finishFallbackState はフォールバック確定後に pending を破棄し、同期済み内容が不正なら
// 次回 Sync でディスク採用／復元できるようハッシュを無効化する。
func (s *Session) finishFallbackState() (dropped int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dropped = len(s.pending)
	if dropped > 0 {
		s.pending = nil
		// ターン確定後の再構築で、破棄した応答の部分保存行も片付ける。
		s.projectionDirty = true
	}
	if index, err := firstInvalidMessage(s.items); index >= 0 {
		s.hash = ""
		s.projectionDirty = true
		s.logger.Warn("同期済みの transcript が不正なため次回同期でディスクから復旧します",
			"session_id", s.id, "error", err)
	}
	return dropped
}

// Sync は外部編集の検出・採用・復元と、transcript / last-good / DB 投影の更新を行う。
func (s *Session) Sync(ctx context.Context) (*SyncResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncLocked(ctx)
}

// syncLocked は Sync の本体。s.mu を保持した状態で呼ぶ。
func (s *Session) syncLocked(ctx context.Context) (*SyncResult, error) {
	pending := s.pendingMessages()

	data, readErr := s.file.Read()
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return nil, readErr
	}

	plan, err := s.decideSync(data, exists, pending)
	if err != nil {
		return nil, err
	}
	// モデルが assistant に書いた data URL 画像を添付へ取り込む（R-ATT-1）。
	normalized, normalizedImages, err := s.normalizeAssistantImages(ctx, plan.final)
	if err != nil {
		return nil, err
	}
	if normalizedImages {
		// 取り込みでメッセージを落とすことがあるため、書き込み前に検証する（R-SES-3）。
		if err := transcript.Validate(normalized); err != nil {
			return nil, fmt.Errorf("画像を取り込んだ transcript が不正です: %w", err)
		}
		plan.final = normalized
		plan.rebuild = true
	}
	if !plan.rebuild && len(pending) == 0 {
		plan.result.Messages = len(s.items)
		return &plan.result, nil
	}

	if err := s.persistSync(ctx, &plan); err != nil {
		return nil, err
	}
	return &plan.result, nil
}

// syncPlan は decideSync が決めた 1 回の同期の方針。
type syncPlan struct {
	// result は Sync の戻り値のうち、判定で決まる項目（Adopted / Recovered / Notified）。
	// Messages は保存を終えた時点で埋める。
	result SyncResult
	// final はファイルと DB 投影へ書く transcript の内容。
	final []transcript.Message
	// rebuild は DB 投影を作り直すか。false なら未保存末尾項目の追記だけを行う。
	rebuild bool
	// recoveryReason は last-good から復元した理由。空なら復元していない。
	recoveryReason string
}

// decideSync は読み込んだ transcript と未保存末尾項目から、今回の同期方針を決める。
//
// s.mu を保持した状態で呼ぶ。書き込みは行わない。
func (s *Session) decideSync(data []byte, exists bool, pending []transcript.Message) (syncPlan, error) {
	plan := syncPlan{}
	switch {
	case exists && transcriptHash(data) == s.hash:
		// 外部編集なし。メモリ上の同期済み内容に未保存の末尾項目を足す。
		plan.final = make([]transcript.Message, 0, len(s.items)+len(pending))
		plan.final = append(plan.final, s.items...)
		plan.final = append(plan.final, pending...)
		if len(pending) > 0 {
			if err := transcript.Validate(plan.final); err != nil {
				return syncPlan{}, fmt.Errorf("追記するメッセージが不正です: %w", err)
			}
		}
		// ファイル更新後に DB 投影だけが失敗した場合は、投影を作り直す。
		plan.rebuild = s.projectionDirty
	case exists:
		parsed, parseErr := transcript.Parse(data)
		if parseErr == nil {
			// ツール呼び出しと結果の間に挟まったメッセージを直してから採用する。
			// 挟まったままだと Responses が 400 で拒否する。
			parsed, _ = transcript.NormalizeToolOrder(parsed)
			// 妥当な外部編集を採用する。編集版＋未保存末尾項目（R-AGT-5 / A26）。
			// 編集版の裏配列を書き換えないよう、連結した新しいスライスを作る。
			plan.final = slices.Concat(parsed, pending)
			if err := transcript.Validate(plan.final); err != nil {
				s.logger.Warn("外部編集に未保存末尾項目を足すと不正になるため、編集版だけを採用します",
					"session_id", s.id, "error", err)
				plan.final = parsed
			}
			plan.result.Adopted = true
			plan.rebuild = true
		} else {
			// 破損。last-good ＋未保存末尾項目へ復元する（A22 / A29）。
			plan.final = s.restore(pending, fmt.Sprintf("%s（理由: %v）。", corruptNotePrefix, parseErr))
			plan.recoveryReason = fmt.Sprintf("transcript.json の解析に失敗しました: %v", parseErr)
			plan.result.Recovered = true
			plan.result.Notified = true
			plan.rebuild = true
		}
	default:
		// transcript.json が無い。これも破損として直前の正常版へ戻す。
		plan.final = s.restore(pending, missingNote)
		plan.recoveryReason = "transcript.json が見つかりませんでした"
		plan.result.Recovered = true
		plan.result.Notified = true
		plan.rebuild = true
	}
	return plan, nil
}

// persistSync は transcript ファイル・last-good・DB 投影を更新し、plan に結果を埋める。
//
// s.mu を保持した状態で呼ぶ。ファイル書き込みの順序（transcript → メモリ確定 →
// last-good → DB 投影）は変えない。
func (s *Session) persistSync(ctx context.Context, plan *syncPlan) error {
	offset := len(s.items)
	pendingRows := s.pending
	encoded, err := transcript.Marshal(plan.final)
	if err != nil {
		return err
	}
	hash := transcript.Hash(encoded)
	if err := s.file.Write(encoded); err != nil {
		return err
	}
	// ファイル書き込み成功時点でメモリを確定する。DB 投影が失敗しても、
	// 次回 Sync は同一末尾項目を外部編集として二重採用しない。
	s.items = plan.final
	s.hash = hash
	s.pending = nil
	s.projectionDirty = true
	if err := s.file.WriteLastGood(encoded); err != nil {
		return err
	}

	now := time.Now()
	err = db.WithTx(ctx, s.repos.DB, func(tx *sql.Tx) error {
		repos := s.repos.WithTx(tx)
		if plan.rebuild {
			if err := rebuildProjection(ctx, repos, s.id, plan.final, now); err != nil {
				return err
			}
		} else if err := appendProjection(ctx, repos, s.id, offset, pendingRows, now); err != nil {
			return err
		}
		return repos.Sessions.SetTranscriptHash(ctx, s.id, hash, now)
	})
	if err != nil {
		return fmt.Errorf("transcript の同期に失敗しました: %w", err)
	}

	s.projectionDirty = false
	// transcript・last-good・DB 投影が揃った時点で復旧内容をトレースへ残す（R-TRC-1）。
	if plan.result.Recovered {
		s.recordRecovery(recoveryEntry{
			Action:   recoveryTranscriptRestore,
			Reason:   plan.recoveryReason,
			Messages: len(plan.final),
		})
	}
	plan.result.Messages = len(plan.final)
	return nil
}

// restore は last-good と未保存末尾項目を復元対象にし、[harness] 通知を 1 回だけ末尾へ足す。
func (s *Session) restore(pending []transcript.Message, note string) []transcript.Message {
	var base []transcript.Message
	lastGood, err := s.file.ReadLastGood()
	switch {
	case err == nil:
		base = lastGood
	case s.items != nil:
		base = s.items
		s.logger.Warn("last-good を読めないため、メモリ上の同期済み内容で復元します",
			"session_id", s.id, "error", err)
	default:
		base = []transcript.Message{}
		s.logger.Warn("last-good もメモリ上の同期済み内容も無いため、空の transcript で復元します",
			"session_id", s.id, "error", err)
	}

	noteMessage := transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent(note)}
	final := make([]transcript.Message, 0, len(base)+len(pending)+1)
	final = append(final, base...)
	final = append(final, pending...)
	if err := transcript.Validate(final); err != nil {
		s.logger.Warn("未保存末尾項目を復元に足すと不正になるため、正常版だけを復元します",
			"session_id", s.id, "error", err)
		// base は last-good やメモリ上の内容を指しうるため、裏配列を共有しない形で組み立てる。
		return slices.Concat(base, []transcript.Message{noteMessage})
	}
	return append(final, noteMessage)
}

// pendingMessages は未保存の末尾項目を取り出す。s.mu を保持して呼ぶ。
func (s *Session) pendingMessages() []transcript.Message {
	messages := make([]transcript.Message, len(s.pending))
	for i, pending := range s.pending {
		messages[i] = pending.message
	}
	return messages
}

// appendProjection は未保存の末尾項目だけを messages へ追記する。
func appendProjection(
	ctx context.Context, repos *repository.Repos, sessionID string, offset int, pending []pendingMessage, now time.Time,
) error {
	for i, item := range pending {
		row, err := messageRow(item.message, sessionID, offset+i, item.turnID, now)
		if err != nil {
			return err
		}
		// 部分保存した同じ位置の行は内容で置き換える（R-SES-4）。
		messageID, err := repos.Messages.Upsert(ctx, row)
		if err != nil {
			return err
		}
		if err := linkAttachments(ctx, repos, sessionID, item.message, messageID); err != nil {
			return err
		}
	}
	return nil
}

// linkAttachments は attachment://<id> を messages.id へ再対応付けする。
func linkAttachments(
	ctx context.Context, repos *repository.Repos, sessionID string, message transcript.Message, messageID int64,
) error {
	for _, id := range transcript.AttachmentIDs(message) {
		if err := repos.Attachments.SetMessageID(ctx, id, sessionID, messageID); err != nil {
			return err
		}
	}
	return nil
}
