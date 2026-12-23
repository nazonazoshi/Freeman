package chat

import (
	"context"

	"freeman/internal/config"
)

// SessionMenuSessions はヘッダーの既存セッションメニュー用に、cwd ごとの
// 最新セッションを設定 `session_menu.max_per_cwd` 件ずつ返す（全体は更新の新しい順）。
// excludeID のセッション（閲覧中の現在セッション）は除く。
//
// ゴミ箱行き・一時セッション・サブエージェントの子は含めない。
func (s *Service) SessionMenuSessions(ctx context.Context, excludeID string) ([]SessionRow, error) {
	// 設定再読み込みと競合しないよう RLock で読む。
	s.mu.RLock()
	limit := s.cfg.SessionMenu.MaxPerCWD
	s.mu.RUnlock()
	if limit <= 0 {
		limit = config.DefaultSessionMenuMaxPerCWD
	}
	records, err := s.repos.Sessions.ListRecentPerCWD(ctx, limit, excludeID)
	if err != nil {
		return nil, err
	}
	rows := make([]SessionRow, 0, len(records))
	for _, record := range records {
		title := derefTitle(record.Title)
		if title == "" {
			title = s.untitledTitle()
		}
		rows = append(rows, SessionRow{
			ID:        record.ID,
			Title:     title,
			CWD:       record.CWD,
			UpdatedAt: record.UpdatedAt,
			Kind:      record.Kind,
		})
	}
	return rows, nil
}
