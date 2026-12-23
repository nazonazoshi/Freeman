package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"uuid"

	"freeman/internal/apperr"
	"freeman/internal/run"
)

// 追記キュー（R-AGT-10）の利用者向けメッセージ。
const (
	// msgFollowupEmpty は本文が空のときの文言。
	msgFollowupEmpty = "追記するメッセージを入力してください。"
	// msgFollowupTooMany はキュー上限に達したときの文言。
	msgFollowupTooMany = "追記キューが一杯です。実行中のターンが終わるまでお待ちください。"
	// msgFollowupRunning はキュー済みターンの開始に失敗したときの文言。
	msgFollowupStartFailed = "追記キューのターンを開始できませんでした。"
	// msgFollowupNotQueued は取り消し対象がキューに無いときの文言。
	msgFollowupNotQueued = "追記キューにありません（既に実行されたか、取り消し済みです）。"
)

// followupLimit は 1 セッションで保持する追記キューの件数上限。
const followupLimit = 16

// Followup は追記キューに積まれた 1 件。
type Followup struct {
	// ID は積んだ 1 件を識別する ID。画面の待機表示の対応付けに使う。
	ID string
	// Text は利用者の本文。
	Text string
	// AttachmentIDs はアップロード済みの添付 ID。
	AttachmentIDs []string
	// CreatedAt は受け付けた時刻。
	CreatedAt time.Time
}

// followupQueue はセッション単位の追記キュー。
//
// 実行中のターンが終わったら先頭から 1 件ずつ取り出し、新しいターンとして即座に開始する。
// 差し込み（実行中のターンへ追記）とは異なり、ターンの終了を待ってから実行する。
type followupQueue struct {
	mu    sync.Mutex
	items map[string][]Followup
	// starting はキューから取り出して開始処理中のセッション。二重開始を防ぐ。
	starting map[string]bool
	// started はターンとして開始済みの項目 ID。待機表示から外すために使う。
	started map[string]map[string]struct{}
}

// Followup はメッセージを追記キューへ積む（R-AGT-10）。
//
// 実行中のターンがあればその終了時に、無ければ即座に新しいターンとして開始する。
// 開始は必ずキュー経由で行い、順序を守る。直接 StartWithAttachments を呼ぶと、
// 実行枠が埋まっているときにターン行と user メッセージを作ってから失敗し、
// 同じ本文が transcript に二重に残る。
func (s *Service) Followup(
	ctx context.Context, sessionID, text string, attachmentIDs []string,
) (*Started, error) {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" && len(attachmentIDs) == 0 {
		return nil, apperr.New(apperr.KindValidation, msgFollowupEmpty, nil)
	}
	if limit := s.cfg.Limits.MessageMaxRunes; limit > 0 && utf8.RuneCountInString(text) > limit {
		return nil, apperr.New(apperr.KindValidation,
			fmt.Sprintf("メッセージが長すぎます（上限 %s 文字）。", formatInt(limit)), nil)
	}
	// 子セッションは閲覧専用。ここで拒否しないとキューに積まれて POST が成功してしまう
	// （Followup は StartWithAttachments を通らない独立した入口、R-SUB-21a）。
	if err := s.requireWritable(ctx, sessionID); err != nil {
		return nil, err
	}
	item := Followup{
		ID:            newFollowupID(),
		Text:          text,
		AttachmentIDs: attachmentIDs,
		CreatedAt:     time.Now(),
	}
	if !s.followups.push(sessionID, item) {
		return nil, apperr.New(apperr.KindConflict, msgFollowupTooMany, nil)
	}
	// busy 判定から push までの間にターンが終わると、終了通知の StartFollowup は
	// 空のキューを見て戻ってしまう。積んだ後にもう一度起動する。二重起動は
	// StartFollowup の starting ガードで防ぐ。
	started := s.StartFollowup(sessionID)
	if started == nil || started.FollowupID != item.ID {
		// 開始されなかった（実行中、または別の項目が先に開始された）。
		return &Started{FollowupID: item.ID}, nil
	}
	return started, nil
}

// CancelFollowup は追記キューから 1 件を取り消す（R-AGT-10）。
//
// 開始処理中に取り出された項目はこの対象からは外れる（既にターンが始まっている）。
// 開始処理中との競合は starting ガード上で startNext が pop 済みかどうかで判定し、
// pop 済みなら取り消せない。キューに無い項目は 409。
func (s *Service) CancelFollowup(ctx context.Context, sessionID, followupID string) error {
	if err := s.requireWritable(ctx, sessionID); err != nil {
		return err
	}
	if !s.followups.remove(sessionID, followupID) {
		return apperr.New(apperr.KindConflict, msgFollowupNotQueued, nil)
	}
	return nil
}

// Followups はセッションの追記キューを返す（画面表示用）。
//
// ターンとして開始済みの項目は、実行中ターンとして画面に出るため含めない。
// 開始済みの判定は mu の保持中に済ませる。内側のマップをロック外で読むと
// unmarkStarted の delete と競合する。
func (s *Service) Followups(sessionID string) []Followup {
	items := s.followups.list(sessionID)
	if len(items) == 0 {
		return nil
	}
	q := &s.followups
	q.mu.Lock()
	defer q.mu.Unlock()
	started := q.started[sessionID]
	pending := make([]Followup, 0, len(items))
	for _, item := range items {
		if _, ok := started[item.ID]; ok {
			continue
		}
		pending = append(pending, item)
	}
	return pending
}

// push はキューへ積む。上限を超えたら false。
func (q *followupQueue) push(sessionID string, item Followup) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.items == nil {
		q.items = map[string][]Followup{}
	}
	if len(q.items[sessionID]) >= followupLimit {
		return false
	}
	q.items[sessionID] = append(q.items[sessionID], item)
	return true
}

// pushFront はキューの先頭へ戻す。上限まで積まれていれば false。
func (q *followupQueue) pushFront(sessionID string, item Followup) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.items == nil {
		q.items = map[string][]Followup{}
	}
	if len(q.items[sessionID]) >= followupLimit {
		return false
	}
	q.items[sessionID] = append([]Followup{item}, q.items[sessionID]...)
	return true
}

// list はキューの複製を返す。
func (q *followupQueue) list(sessionID string) []Followup {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items[sessionID]
	return append([]Followup(nil), items...)
}

// remove はキューから ID の 1 件を取り除く。見付からなければ false。
func (q *followupQueue) remove(sessionID, followupID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items[sessionID]
	for i, item := range items {
		if item.ID == followupID {
			items = append(items[:i], items[i+1:]...)
			if len(items) == 0 {
				delete(q.items, sessionID)
			} else {
				q.items[sessionID] = items
			}
			return true
		}
	}
	return false
}

// pop は先頭の 1 件を取り出す。空なら ok=false。
func (q *followupQueue) pop(sessionID string) (Followup, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items[sessionID]
	if len(items) == 0 {
		delete(q.items, sessionID)
		return Followup{}, false
	}
	item := items[0]
	q.items[sessionID] = items[1:]
	if len(q.items[sessionID]) == 0 {
		delete(q.items, sessionID)
	}
	return item, true
}

// clear はセッションのキューを空にする（削除時）。
func (q *followupQueue) clear(sessionID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.items, sessionID)
	delete(q.started, sessionID)
}

// retryDelay は開始できなかった追記を再試行するまでの待ち時間。
//
// 実行枠（他セッションのターン）が空くのは終了通知では分からないため、短い間隔で
// 再試行する。待ち時間は倍々に延ばし、上限で頭打ちにする。
const (
	retryDelay = 500 * time.Millisecond
	// maxRetryDelay は再試行の上限待ち時間。これを超える間隔にはしない。
	maxRetryDelay = 30 * time.Second
)

// startNext はキューの先頭 1 件をターンとして開始する。
//
// 実行中のターンが無いときだけ呼ぶ。開始したターンの終了時に再び呼ばれるため、
// キューは 1 ターンずつ順に実行される。
//
// 開始の可否は StartWithAttachments を呼ぶ前に確かめる。同関数はターン行と user
// メッセージを transcript へ入れてから実行枠を取るため、失敗してから再キューすると
// 同じ本文が二重に残る。開始できないときは項目をキューの先頭へ戻して待機表示を
// 復元し、少し待って再試行する。
func (s *Service) startNext(sessionID string) *Started {
	item, ok := s.followups.pop(sessionID)
	if !ok {
		return nil
	}
	// キューから外した項目は待機表示から外す。開始できなかったら記録を取り消して戻す。
	s.markStarted(sessionID, item.ID)
	// 開始できる状態かを先に確かめる。StartWithAttachments はターン行と user メッセージを
	// 作ってから実行枠を取るため、失敗してから再キューすると同じ本文が二重に残る。
	if !s.runs.Available(sessionID) {
		s.unmarkStarted(sessionID, item.ID)
		s.followups.pushFront(sessionID, item)
		s.retryLater(sessionID, item.ID, 0)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	started, err := s.StartWithAttachments(ctx, sessionID, item.Text, item.AttachmentIDs)
	cancel()
	if err != nil {
		// 別の経路が先にターンを開始した（ErrSessionBusy）場合は、失敗ではなく
		// 順番待ちとして先頭へ戻す。通知すると利用者を不必要に驚かせる。
		if errors.Is(err, run.ErrSessionBusy) {
			s.unmarkStarted(sessionID, item.ID)
			s.followups.pushFront(sessionID, item)
			s.logger.Debug("追記キューの開始が別のターンと競合したため、順番待ちへ戻します",
				"session_id", sessionID, "followup_id", item.ID)
			return nil
		}
		// 実行枠の競合（429）は時間をおけば実行できる。再キューして再試行する。
		// ここへ来るのは空き確認と開始の間の競合だけだが、本文は既に transcript へ
		// 入っているため、再キューすると二重になる。利用者へ通知して待機表示から外す。
		s.logger.Warn("追記キューのターンを開始できませんでした",
			"session_id", sessionID, "followup_id", item.ID, "error", err)
		s.unmarkStarted(sessionID, item.ID)
		s.notifyFollowup(sessionID, EventFollowupFailed, FollowupFailed{
			FollowupID: item.ID,
			Message:    msgFollowupStartFailed,
			Requeued:   false,
		})
		return nil
	}
	if started != nil {
		started.FollowupID = item.ID
	}
	return started
}

// retryLater は開始できなかった追記を、少し待ってから再試行する。
//
// 実行枠の解放は他セッションのターン終了に依存し、このセッションへ通知されない。
// そこで待ち時間を倍にしながら、実行できるまで再試行する。項目は破棄しない。
func (s *Service) retryLater(sessionID, followupID string, attempt int) {
	delay := min(retryDelay<<min(attempt, 6), maxRetryDelay)
	time.AfterFunc(delay, func() {
		if s.retryStart(sessionID) {
			return
		}
		// 実行枠が空くまで待ち続ける。項目は破棄せず、待機表示のまま残す。
		s.retryLater(sessionID, followupID, attempt+1)
	})
}

// retryStart はキューの開始を試み、開始できたら true を返す。
//
// StartFollowup は開始できなかった場合もエラーを返さないため、呼び出し後に
// 「このセッションのターンが実行中になったか」で判定する。
func (s *Service) retryStart(sessionID string) bool {
	// 削除予約中は再試行を止める（削除側がキューを破棄し、削除完了後に予約を閉じる）。
	if s.hasDeleteRequest(sessionID) {
		return true
	}
	if _, busy := s.runs.ActiveSession(sessionID); busy {
		return false
	}
	if len(s.followups.list(sessionID)) == 0 {
		return true
	}
	return s.StartFollowup(sessionID) != nil
}

// StartFollowup は実行中ターンの終了後に呼び、追記キューを 1 件実行する。
//
// RunManager の終了通知から呼ばれる。実行中のターンが残っていれば何もしない。
func (s *Service) StartFollowup(sessionID string) *Started {
	if _, busy := s.runs.ActiveSession(sessionID); busy {
		return nil
	}
	// 削除予約中は次のターンを開始しない（TrashSession がキューを退避・破棄する）。
	if s.hasDeleteRequest(sessionID) {
		return nil
	}
	s.followups.mu.Lock()
	if s.followups.starting[sessionID] {
		s.followups.mu.Unlock()
		return nil
	}
	if len(s.followups.items[sessionID]) == 0 {
		s.followups.mu.Unlock()
		return nil
	}
	if s.followups.starting == nil {
		s.followups.starting = map[string]bool{}
	}
	s.followups.starting[sessionID] = true
	s.followups.mu.Unlock()
	defer func() {
		s.followups.mu.Lock()
		delete(s.followups.starting, sessionID)
		s.followups.mu.Unlock()
	}()
	return s.startNext(sessionID)
}

// newFollowupID は追記 1 件の識別 ID を採番する。推測不要なので短い乱数でよい。
func newFollowupID() string {
	return uuid.New().String()
}

// markStarted は開始した項目を待機表示の対象から外す。
func (s *Service) markStarted(sessionID, followupID string) {
	if followupID == "" {
		return
	}
	q := &s.followups
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.started == nil {
		q.started = map[string]map[string]struct{}{}
	}
	set := q.started[sessionID]
	if set == nil {
		set = map[string]struct{}{}
		q.started[sessionID] = set
	}
	set[followupID] = struct{}{}
}

// unmarkStarted は開始済みの記録を取り消し、待機表示へ戻す。
func (s *Service) unmarkStarted(sessionID, followupID string) {
	if followupID == "" {
		return
	}
	q := &s.followups
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.started[sessionID], followupID)
}
