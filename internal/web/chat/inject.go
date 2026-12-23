// Package chat の差し込み（R-AGT-9）。
package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"uuid"

	"freeman/internal/apperr"
	"freeman/internal/attachment"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
)

// 差し込みの利用者向けメッセージ。
const (
	// msgInjectNoTurn は実行中のターンが無いときの文言。
	msgInjectNoTurn = "実行中のターンがありません。送信すると新しいターンになります。"
	// msgInjectEmpty は本文が空のときの文言。
	msgInjectEmpty = "差し込むメッセージを入力してください。"
)

// Inject は実行中のターンへ利用者メッセージを差し込む（R-AGT-9）。
//
// 差し込みはターンを止めずに積まれ、次のモデル呼び出しの直前に transcript へ追記される。
// 実行中のターンが無ければ 409 を返す。
func (s *Service) Inject(ctx context.Context, sessionID, text string, attachmentIDs []string) (string, error) {
	return s.InjectWithID(ctx, sessionID, text, attachmentIDs, uuid.New().String())
}

// InjectWithID は差込を一意な ID で受け付け、SSE にも同じ ID を通知する。
// 戻り値のturnIDは受理したターン。差込後にターンが終了しても識別できる。
func (s *Service) InjectWithID(ctx context.Context, sessionID, text string, attachmentIDs []string, injectID string) (string, error) {
	injectID = strings.TrimSpace(injectID)
	if injectID == "" {
		injectID = uuid.New().String()
	}
	if utf8.RuneCountInString(injectID) > 128 {
		return "", apperr.New(apperr.KindValidation, "差込IDが長すぎます。", nil)
	}
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" && len(attachmentIDs) == 0 {
		return "", apperr.New(apperr.KindValidation, msgInjectEmpty, nil)
	}
	if limit := s.cfg.Limits.MessageMaxRunes; limit > 0 && utf8.RuneCountInString(text) > limit {
		return "", apperr.New(apperr.KindValidation,
			fmt.Sprintf("メッセージが長すぎます（上限 %s 文字）。", formatInt(limit)), nil)
	}
	if err := s.requireWritable(ctx, sessionID); err != nil {
		return "", err
	}
	attachments, err := s.resolveAttachments(ctx, sessionID, attachmentIDs)
	if err != nil {
		return "", err
	}
	content := attachment.ComposeUserContent(text, attachments)
	// SSE通知をターン終端通知より前に配信しつつ、injectMuを配信中は保持しない。
	s.injectEventMu.Lock()
	s.injectMu.Lock()
	sess, ok := s.inject[sessionID]
	if !ok || s.injectTurn[sessionID] == "" {
		s.injectMu.Unlock()
		s.injectEventMu.Unlock()
		return "", apperr.New(apperr.KindConflict, msgInjectNoTurn, ErrTurnNotRunning)
	}
	turnID := s.injectTurn[sessionID]
	err = sess.InjectWithIDForTurn(turnID, injectID, content)
	s.injectMu.Unlock()
	if err != nil {
		if errors.Is(err, session.ErrInjectionClosed) {
			s.injectEventMu.Unlock()
			return "", apperr.New(apperr.KindConflict, msgInjectNoTurn, errors.Join(ErrTurnNotRunning, err))
		}
		if errors.Is(err, session.ErrDuplicateInjection) {
			s.injectEventMu.Unlock()
			return "", apperr.New(apperr.KindConflict, "この差込IDはすでに使用されています。", err)
		}
		s.injectEventMu.Unlock()
		return "", apperr.New(apperr.KindValidation, msgInjectEmpty, err)
	}
	s.notifyInjected(turnID, injectID, text, attachments)
	s.injectEventMu.Unlock()
	return turnID, nil
}

// registerInjection は実行中のセッションを差し込みの受け付け先として登録する。
func (s *Service) registerInjection(sess *session.Session, turnID string) {
	s.injectMu.Lock()
	defer s.injectMu.Unlock()
	if s.inject == nil {
		s.inject = map[string]*session.Session{}
		s.injectTurn = map[string]string{}
	}
	s.inject[sess.ID()] = sess
	s.injectTurn[sess.ID()] = turnID
}

// unregisterInjection は対象ターンの差し込み受付だけを止める。
func (s *Service) unregisterInjection(sessionID, turnID string) {
	s.injectMu.Lock()
	defer s.injectMu.Unlock()
	if s.injectTurn[sessionID] != turnID {
		return
	}
	delete(s.inject, sessionID)
	delete(s.injectTurn, sessionID)
}

// EventFollowupFailed は追記キューの開始に失敗したことを伝える SSE イベント名。
const EventFollowupFailed = "followup_failed"

// FollowupFailed は追記キューの開始失敗を伝えるペイロード。
// WithEventSeq は SSE の連番を載せた複製を返す（run から参照できない型のため）。
func (f FollowupFailed) WithEventSeq(seq int64) any {
	f.EventSeq = seq
	return f
}

type FollowupFailed struct {
	// EventSeq は SSE の連番。broadcast 時に埋まる（§4.7）。
	EventSeq int64 `json:"event_seq,omitempty"`
	// FollowupID は失敗した 1 件の ID。
	FollowupID string `json:"followup_id"`
	// Message は利用者向けの文言。
	Message string `json:"message"`
	// Requeued はキューへ戻せたか。false なら破棄された。
	Requeued bool `json:"requeued"`
}

// notifyFollowup は追記キューの通知を購読者へ配信する。実行中ターンが無ければ何もしない。
func (s *Service) notifyFollowup(sessionID, name string, payload any) {
	turnID, ok := s.runs.ActiveSession(sessionID)
	if !ok {
		return
	}
	s.runs.Broadcast(turnID, name, payload)
}

// notifyInjected は受け付けた差し込みを購読者へ配信する。表示を先に更新するためだけに使う。
func (s *Service) notifyInjected(turnID, injectID, text string, attachments []attachment.Meta) {
	shown := make([]run.InjectedAttachment, 0, len(attachments))
	for _, item := range attachments {
		entry := run.InjectedAttachment{ID: item.ID, Kind: item.Kind, Filename: item.Filename}
		if item.Width != nil {
			entry.Width = *item.Width
		}
		if item.Height != nil {
			entry.Height = *item.Height
		}
		shown = append(shown, entry)
	}
	s.runs.Broadcast(turnID, run.EventInject, run.Injected{InjectID: injectID, Text: text, Attachments: shown})
}

// notifySubagentFinished は async 子の完了通知を親ターンのキューへ入れる（第2期 §6.5）。
//
// 対象セッションが実行中（inject 登録済み）でなければ何もしない。
// DB の notified_at は NULL のまま残り、次のターンで drain される（§6.6）。
// 通知失敗は子の実行結果を変えないため、警告ログだけ出す。
func (s *Service) notifySubagentFinished(parentSessionID string, n subagent.Notification) {
	// 削除予約中の親は、実行中だった子が完了したこの時点で削除を再試行する。
	if s.hasDeleteRequest(parentSessionID) {
		s.attemptRequestedDelete(parentSessionID)
		return
	}
	s.injectMu.Lock()
	sess, ok := s.inject[parentSessionID]
	if !ok || s.injectTurn[parentSessionID] == "" {
		s.injectMu.Unlock()
		return
	}
	err := sess.InjectHarnessNote(n.RunID, n.Text)
	s.injectMu.Unlock()
	if err != nil && !errors.Is(err, session.ErrInjectionClosed) {
		s.logger.Warn("サブエージェント完了通知の差し込みに失敗しました",
			"run_id", n.RunID, "session_id", parentSessionID, "error", err)
	}
}
