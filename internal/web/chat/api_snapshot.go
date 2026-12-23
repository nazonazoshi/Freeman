package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/repository"
	"freeman/internal/run"
)

// APISnapshot は API 用スナップショットの素データ（§4.5）。
// handler 側 DTO へ変換する。repository 型はここに閉じ、JSON 化は handler が行う。
type APISnapshot struct {
	ID           string
	Title        string
	CWD          string
	Provider     string
	Model        string
	Kind         string
	Status       string // idle / running
	ActiveTurnID string // 空なら実行中なし
	LatestTurn   *repository.Turn
	Result       *string // 直近の正常完了ターンの最終アシスタント本文。無ければ nil
	Followups    []APIFollowup
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// APIFollowup は追記キューの 1 件。
type APIFollowup struct {
	ID        string
	Text      string
	CreatedAt time.Time
}

// APIListRow は一覧 1 行分の素データ。各行の active_turn_id / status を含む。
type APIListRow struct {
	ID           string
	Title        string
	CWD          string
	Provider     string
	Model        string
	Kind         string
	Status       string
	ActiveTurnID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// APISnapshotFor は完全一致 ID でセッションのスナップショット素データを組む（§5.3）。
// セッション行・実行中ターン・最新ターン・最終結果・追記キューを既存メソッドから集める。
// セッションが無ければ 404 相当の apperr を返すよう OpenSession 経由で判定する。
func (s *Service) APISnapshotFor(ctx context.Context, sessionID string) (*APISnapshot, error) {
	// セッション行は sessions テーブルを直接読む（OpenSession は transcript 同期を伴うため
	// ポーリング時の再取得では重い。存在・削除済み判定はここで揃える）。
	record, err := s.repos.Sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
		}
		return nil, err
	}
	if record.DeletedAt != nil {
		return nil, apperr.New(apperr.KindNotFound, msgSessionTrashed, nil)
	}
	if record.Ephemeral {
		return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	turns, err := s.Turns(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	snap := &APISnapshot{
		ID:        record.ID,
		Title:     derefTitle(record.Title),
		CWD:       record.CWD,
		Provider:  record.Provider,
		Model:     record.Model,
		Kind:      record.Kind,
		CreatedAt: record.CreatedAt,
		UpdatedAt: record.UpdatedAt,
		Status:    "idle",
	}
	if turnID, busy := s.ActiveTurn(sessionID); busy {
		snap.Status = "running"
		snap.ActiveTurnID = turnID
	}
	if len(turns) > 0 {
		latest := turns[len(turns)-1]
		snap.LatestTurn = &latest
		// running のまま DB に残るターン（子など Manager 外）は実行中として扱う。
		if snap.ActiveTurnID == "" && latest.Status == repository.TurnRunning {
			snap.Status = "running"
			snap.ActiveTurnID = latest.ID
		}
	}
	// result は直近の正常完了ターンの最終アシスタント本文だけ。
	// 完了ターン無し・実行中・error/stopped_* の部分本文は入れない。
	if completed := latestCompletedTurn(turns); completed != nil {
		messages, err := s.repos.Messages.ListBySession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if text := completedAssistantText(messages, completed); text != "" {
			snap.Result = &text
		}
	}
	for _, f := range s.Followups(sessionID) {
		snap.Followups = append(snap.Followups, APIFollowup{ID: f.ID, Text: f.Text, CreatedAt: f.CreatedAt})
	}
	if snap.Followups == nil {
		snap.Followups = []APIFollowup{}
	}
	return snap, nil
}

// APIListSessions は更新日時降順の一覧素データをカーソル付きで返す。
// limit は呼び出し側で検証済み（上限丸め・下限チェック）であること。
// カーソルがあれば次ページの行だけを返す。戻り値の next は次のカーソル素データ。
func (s *Service) APIListSessions(
	ctx context.Context, limit int, cursor *repository.SessionCursor,
) ([]APIListRow, *repository.SessionCursor, error) {
	// limit+1 件取って次ページ有無を判定する。
	records, err := s.repos.Sessions.List(ctx, repository.ListOptions{
		Limit:            limit + 1,
		Cursor:           cursor,
		Kind:             repository.KindRoot,
		ExcludeEphemeral: true,
	})
	if err != nil {
		return nil, nil, err
	}
	// 子は DB で kind=root に絞って取得済み（Kind 条件）。
	filtered := records
	hasNext := len(filtered) > limit
	page := filtered
	if hasNext {
		page = filtered[:limit]
	}
	// 実行中ターンは Manager 基準で引く（親セッション）。
	activeBySession := make(map[string]string)
	for _, turn := range s.runs.ActiveTurns() {
		activeBySession[turn.SessionID] = turn.TurnID
	}
	rows := make([]APIListRow, 0, len(page))
	for _, rec := range page {
		row := APIListRow{
			ID:        rec.ID,
			Title:     derefTitle(rec.Title),
			CWD:       rec.CWD,
			Provider:  rec.Provider,
			Model:     rec.Model,
			Kind:      rec.Kind,
			Status:    "idle",
			CreatedAt: rec.CreatedAt,
			UpdatedAt: rec.UpdatedAt,
		}
		if turnID, ok := activeBySession[rec.ID]; ok {
			row.Status = "running"
			row.ActiveTurnID = turnID
		}
		rows = append(rows, row)
	}
	if !hasNext {
		return rows, nil, nil
	}
	last := page[len(page)-1]
	return rows, &repository.SessionCursor{UpdatedAt: last.UpdatedAt, ID: last.ID}, nil
}

// APITurn はターン単体取得の素データ（§4.3）。無ければ 404 相当を返す。
func (s *Service) APITurn(ctx context.Context, turnID string) (*repository.Turn, error) {
	turn, err := s.repos.Turns.Get(ctx, turnID)
	if err != nil {
		return nil, turnError(err)
	}
	record, err := s.repos.Sessions.Get(ctx, turn.SessionID)
	if err != nil {
		return nil, turnError(err)
	}
	if record.Ephemeral {
		return nil, apperr.New(apperr.KindNotFound, msgTurnNotFound, nil)
	}
	return turn, nil
}

// APIUsage は既存 usageFromTurn を流用した利用量素データ。
func APIUsage(turn *repository.Turn) run.Usage {
	return usageFromTurn(turn)
}

// latestCompletedTurn は直近の正常完了ターン（replied / 互換 done）を返す。無ければ nil。
func latestCompletedTurn(turns []repository.Turn) *repository.Turn {
	for _, turn := range slices.Backward(turns) {
		if turn.Status == repository.TurnReplied || turn.Status == repository.TurnDone {
			return &turn
		}
	}
	return nil
}

// completedAssistantText は完了ターンに属する最後のアシスタント本文を返す。
// 投影は pending 経由で turn_id が付くため、そのターンに限定する。
// turn_id が無い行は所属ターンを特定できないので採用しない
// （完了ターンより後のターンの本文を result に混ぜないため）。
func completedAssistantText(messages []repository.Message, turn *repository.Turn) string {
	for _, m := range slices.Backward(messages) {
		if m.Role != "assistant" || m.Content == "" || m.TurnID == nil {
			continue
		}
		if *m.TurnID == turn.ID {
			return m.Content
		}
	}
	return ""
}

func derefTitle(title *string) string {
	if title == nil {
		return ""
	}
	return *title
}
