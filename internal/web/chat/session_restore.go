package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/session"
)

// TrashedSessionItem はゴミ箱のルートセッション 1 件分の表示用データ。
type TrashedSessionItem struct {
	ID string
	// Title は DB の title。nil / 空なら空文字（画面側で ID へフォールバックする）。
	Title     string
	DeletedAt time.Time
	// AutoDeleteAt は自動物理削除の予定日時（deleted_at + trash_retention_days）。
	// trash_retention_days が 0（無効）または deleted_at が無いときはゼロ値。
	AutoDeleteAt time.Time
	CWD          string
}

// TrashedList はゴミ箱のルートセッション一覧と総数。
type TrashedList struct {
	Items []TrashedSessionItem
	// Total はゴミ箱のルート総数（一時セッションを除く）。
	Total int
}

// TrashedSessions はゴミ箱のルートセッションを新しい順に返す（復元一覧用）。
// limit が 0 以下なら既定 20 件、offset が負なら 0 とする。
func (s *Service) TrashedSessions(ctx context.Context, limit, offset int) (TrashedList, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.repos.Sessions.ListTrashedRoots(ctx, limit, offset)
	if err != nil {
		return TrashedList{}, err
	}
	total, err := s.repos.Sessions.CountTrashedRoots(ctx)
	if err != nil {
		return TrashedList{}, err
	}
	items := make([]TrashedSessionItem, 0, len(rows))
	// 予定日は現在の保持設定で計算する（設定変更に追従。決定事項 11）。
	s.mu.RLock()
	days := s.cfg.SessionRetention.TrashRetentionDays
	s.mu.RUnlock()
	for _, row := range rows {
		title := ""
		if row.Title != nil {
			title = *row.Title
		}
		deletedAt := time.Time{}
		if row.DeletedAt != nil {
			deletedAt = *row.DeletedAt
		}
		autoDeleteAt := time.Time{}
		clamped := clampTrashRetentionDays(days)
		if clamped > 0 && !deletedAt.IsZero() {
			autoDeleteAt = deletedAt.Add(time.Duration(clamped) * 24 * time.Hour)
		}
		items = append(items, TrashedSessionItem{
			ID:           row.ID,
			Title:        title,
			DeletedAt:    deletedAt,
			AutoDeleteAt: autoDeleteAt,
			CWD:          row.CWD,
		})
	}
	return TrashedList{Items: items, Total: total}, nil
}

// RestorePreviewResult は復元の事前確認の結果。
type RestorePreviewResult struct {
	// EvictCount は実行中を除いて実際に押し出せる件数。
	EvictCount int
	// TargetCWD は復元対象ルートの cwd。
	TargetCWD string
}

// RestoreResult は復元の結果。
type RestoreResult struct {
	// Evicted は上限維持のためにゴミ箱へ移したセッション数。
	Evicted int
}

// RestorePreview は復元せず、検証と実際に押し出せる件数を確認する。
// Manager の押し出し件数をそのまま返さず、実行中を除いた選定結果で数える。
func (s *Service) RestorePreview(ctx context.Context, id string) (RestorePreviewResult, error) {
	preview, candidates, err := s.restorePreviewWithCandidates(ctx, id)
	if err != nil {
		return RestorePreviewResult{}, err
	}
	return RestorePreviewResult{EvictCount: len(candidates), TargetCWD: preview.TargetCWD}, nil
}

// RestoreSession はゴミ箱のルートセッションと子孫を復元する。
//
// 実行中のターンがあっても拒否しない（決定事項13）。押し出しはプレビュー時と同じ
// 選定をその場で再計算し直すため、プレビュー後に件数が変わっても実際の押し出し数は
// 再計算値になる。上限が 0（無効）なら押し出しなし。
func (s *Service) RestoreSession(ctx context.Context, id string) (RestoreResult, error) {
	_, candidates, err := s.restorePreviewWithCandidates(ctx, id)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := s.sessions.RestoreByID(ctx, id, candidates); err != nil {
		return RestoreResult{}, classifyRestoreError(err)
	}
	return RestoreResult{Evicted: len(candidates)}, nil
}

// restorePreviewWithCandidates は検証と押し出し候補の選定をまとめて行う。
func (s *Service) restorePreviewWithCandidates(ctx context.Context, id string) (session.RestorePreview, []string, error) {
	preview, err := s.sessions.RestorePreview(ctx, id)
	if err != nil {
		return session.RestorePreview{}, nil, classifyRestoreError(err)
	}
	candidates, err := s.selectEvictCandidates(ctx, preview.TargetCWD, preview.EvictCount)
	if err != nil {
		return session.RestorePreview{}, nil, err
	}
	return preview, candidates, nil
}

// selectEvictCandidates は指定 cwd の保持中ルートを古い順にページを進めながら走査し、
// 実行中のものを除いて need 件まで押し出し候補を選ぶ（M5）。
// 選定自体は Manager 側の共通実装を使い、実行中判定は SetRunningChecker で注入した
// Service の判定（run.Manager・子セッション含む）を用いる。
func (s *Service) selectEvictCandidates(ctx context.Context, cwd string, need int) ([]string, error) {
	if need <= 0 {
		return nil, nil
	}
	return s.sessions.SelectEvictCandidates(ctx, cwd, need)
}

// classifyRestoreError は session 層の復元エラーを apperr へ変換する。
func classifyRestoreError(err error) error {
	switch {
	case errors.Is(err, session.ErrNotFound):
		return apperr.New(apperr.KindNotFound, "ゴミ箱のセッションが見つかりませんでした", err)
	case errors.Is(err, session.ErrNotTrashed):
		return apperr.New(apperr.KindValidation, "すでにゴミ箱にありません", err)
	case errors.Is(err, session.ErrEphemeralRestore):
		return apperr.New(apperr.KindValidation, "一時セッションは復元できません", err)
	default:
		return err
	}
}

// SessionRetentionLimit は現在の cwd ごとの保持上限を返す（0 は無制限）。
// Manager へ getter として注入し、無ロックで共有設定を読む競合を避ける（M2）。
func (s *Service) SessionRetentionLimit() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.SessionRetention.MaxSessionsPerCWD
}

// sessionRunningForEviction は押し出しを避けるべき実行中セッションかを返す。
// (a) DB 上の running ターン、(b) run.Manager / 子用 RunManager の実行中、
// (c) 子セッションで実行中ターンがある場合を実行中とする。
func (s *Service) sessionRunningForEviction(ctx context.Context, sessionID string) (bool, error) {
	if _, busy := s.runs.ActiveSession(sessionID); busy {
		return true, nil
	}
	if s.subagentRuns != nil {
		if _, busy := s.subagentRuns.ActiveSession(sessionID); busy {
			return true, nil
		}
	}
	running, err := s.runningSessions(ctx)
	if err != nil {
		return false, err
	}
	if _, ok := running[sessionID]; ok {
		return true, nil
	}
	children, err := s.sessions.Children(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		if _, ok := running[child.ID]; ok {
			return true, nil
		}
		if _, busy := s.runs.ActiveSession(child.ID); busy {
			return true, nil
		}
		if s.subagentRuns != nil {
			if _, busy := s.subagentRuns.ActiveSession(child.ID); busy {
				return true, nil
			}
		}
	}
	return false, nil
}

// SweepSessionRetention は保持上限の超過分を全 cwd で自動ゴミ箱行きする（第2期）。
// Manager へ委譲する薄いラッパ（起動配線用）。
func (s *Service) SweepSessionRetention(ctx context.Context) (int, error) {
	return s.sessions.SweepSessionRetention(ctx)
}

// UpdateSessionRetention はセッション保持設定を保存し、即時に反映する。
//
// ディスクから読み直した fresh 設定の session_retention 節だけを変えて保存する
// （mcp.go の SetMCPServerEnabled と同型）。メモリ中の s.cfg 全体を保存すると、
// ApplyAppConfig で DB の利用者設定が重なった値が config.json へ永続化されうるため、
// s.cfg は直接書き換えず、保存後に読み直した fresh から SessionRetention だけを
// 差し替える。ReloadConfig は実行中のターンがあると 409 で断るため流用せず、
// 本メソッドは保持設定だけを差し替えることで実行中でも保存できるようにする。
//
// 第2期では保存後に即時掃除する。ただし掃除は SessionRetentionLimit が
// s.mu.RLock を取るため、mu 保持中のまま呼ぶと自己デッドロックする。
// そのため保存部は mu 内、掃除は mu 解放後に分離し、失敗は Warn のみとする。
func (s *Service) UpdateSessionRetention(ctx context.Context, maxPerCWD, trashDays int) (config.SessionRetentionConfig, error) {
	if maxPerCWD < 0 {
		return config.SessionRetentionConfig{}, apperr.New(apperr.KindValidation,
			fmt.Sprintf("session_retention.max_sessions_per_cwd は 0 以上で指定してください: %d", maxPerCWD), nil)
	}
	if trashDays < 0 {
		return config.SessionRetentionConfig{}, apperr.New(apperr.KindValidation,
			fmt.Sprintf("session_retention.trash_retention_days は 0 以上で指定してください: %d", trashDays), nil)
	}

	// 保存部は mu 内、即時掃除は mu 解放後に分離する
	// （掃除が SessionRetentionLimit の RLock を取るため、保持中の呼出しは自己デッドロックする）。
	s.mu.Lock()
	// ディスクの最新設定を読み直し、該当節だけを変えて保存する。
	// これにより DB の利用者設定（ApplyAppConfig で重ねた値）を config.json へ
	// 書き戻すことを避ける（M7）。
	fresh, err := config.LoadWithOptions(s.logger, config.LoadOptions{Home: s.cfg.Home})
	if err != nil {
		s.mu.Unlock()
		return config.SessionRetentionConfig{}, fmt.Errorf("保持設定を保存できませんでした: %w", err)
	}
	fresh.SessionRetention = config.SessionRetentionConfig{
		MaxSessionsPerCWD:  maxPerCWD,
		TrashRetentionDays: trashDays,
	}
	if err := fresh.Save(); err != nil {
		s.mu.Unlock()
		return config.SessionRetentionConfig{}, fmt.Errorf("保持設定を保存できませんでした: %w", err)
	}

	// 保存したファイルを読み直し、SessionRetention だけを差し替える。
	// ReloadConfig 全体は実行中 409 の制約（config_reload.go）があるため使わない。
	reloaded, err := config.ReloadWithOptions(s.logger, config.LoadOptions{Home: s.cfg.Home})
	if err != nil {
		// メモリは旧値のまま（そもそも差し替えていない）。ディスクとメモリの差異はログに残す。
		s.logger.Warn("保持設定を保存しましたが再読み込みに失敗したため、メモリ上の値は旧設定のままです",
			"disk_max_sessions_per_cwd", maxPerCWD, "disk_trash_retention_days", trashDays, "error", err)
		s.mu.Unlock()
		return config.SessionRetentionConfig{}, fmt.Errorf("保持設定を再読み込みできませんでした: %w", err)
	}
	s.cfg.SessionRetention = reloaded.SessionRetention
	s.configSHA256 = configFileSHA256(configPath(s.cfg))
	saved := s.cfg.SessionRetention
	s.logger.Info("セッション保持設定を保存しました",
		"max_sessions_per_cwd", saved.MaxSessionsPerCWD,
		"trash_retention_days", saved.TrashRetentionDays)
	s.mu.Unlock()

	// mu 解放後に即時掃除する（ベストエフォート。失敗しても保存自体は成功）。
	if _, serr := s.SweepSessionRetention(ctx); serr != nil {
		s.logger.Warn("設定保存後の保持掃除に失敗しました", "error", serr)
	}
	return saved, nil
}
