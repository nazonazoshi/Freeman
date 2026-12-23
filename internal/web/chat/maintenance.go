package chat

import (
	"context"
	"fmt"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/session"
)

// compactDB は VACUUM を実行する。テストで呼び出しの有無を確認できるよう分けている。
var compactDB = db.Compact

// msgMaintenanceBusy は実行中のターンがあるときの文言。
//
// 画面（handler）と公開 API のエラーで同じ文言を使うため、ここに置く。
const msgMaintenanceBusy = "ターンを実行中はゴミ箱を片付けられません。実行中のターンが終わるか停止してから再試行してください。"

// MaintenanceResult はゴミ箱の片付けの結果。
type MaintenanceResult struct {
	// Sessions は物理削除したセッション数。
	Sessions int
	// Orphans は DB に行の無い trash のディレクトリを消した数。
	Orphans int
	// FileBytes は片付け後の DB ファイルの大きさ。
	FileBytes int64
	// Warnings は個別の失敗。
	Warnings []string
}

// Maintenance はゴミ箱のセッションを物理削除し、DB をコンパクションする。
//
// 実行中のターンが 1 つでもあれば 409 で断る。削除したディレクトリへ transcript を
// 書き戻すと、消したセッションが復活してしまうためである。手順は
// 「WAL を本体へ書き戻す → DB の DELETE → trash の削除 → VACUUM」の順にする。
func (s *Service) Maintenance(ctx context.Context) (MaintenanceResult, error) {
	if s.runs.ActiveCount() > 0 {
		return MaintenanceResult{}, apperr.New(apperr.KindConflict, msgMaintenanceBusy, nil)
	}
	if err := db.Checkpoint(ctx, s.repos.DB); err != nil {
		return MaintenanceResult{}, err
	}
	purged, err := s.sessions.PurgeTrash(ctx, session.AllTrashBefore(time.Now()))
	if err != nil {
		return MaintenanceResult{}, err
	}
	// 期限切れの冪等キー行も片付ける（§4.9）。失敗は片付け全体を止めない。
	if deleted, err := s.repos.Idempotency.DeleteExpired(ctx, time.Now()); err != nil {
		purged.Warnings = append(purged.Warnings, err.Error())
	} else if deleted > 0 {
		s.logger.Info("期限切れの冪等キーを削除しました", "count", deleted)
	}
	// 個別の失敗は画面には件数だけを出し、詳細はログへ残す。
	for _, warning := range purged.Warnings {
		s.logger.Warn("ゴミ箱の片付けで問題がありました", "detail", warning)
	}
	result := MaintenanceResult{
		Sessions: purged.Sessions,
		Orphans:  purged.Orphans,
		Warnings: purged.Warnings,
	}
	if err := compactDB(ctx, s.repos.DB); err != nil {
		return result, err
	}
	after, err := db.ReadStats(ctx, s.repos.DB)
	if err != nil {
		return result, fmt.Errorf("コンパクション後の状態を読めませんでした: %w", err)
	}
	result.FileBytes = after.FileBytes()
	return result, nil
}

// maxTrashRetentionDays は保持日数の頭打ち。time.Duration（ナノ秒）の積算が
// 約 10.6 万日でオーバーフローし、基準が未来になって全件を物理削除しうるため、
// 現実的な上限（約 100 年）でクランプする。
const maxTrashRetentionDays = 36500

// clampTrashRetentionDays は保持日数を安全な範囲へ収める。
func clampTrashRetentionDays(days int) int {
	if days <= 0 {
		return 0
	}
	if days > maxTrashRetentionDays {
		return maxTrashRetentionDays
	}
	return days
}

// trashRetentionCutoff は now を基準に、期限切れとみなす基準日時を返す。
func trashRetentionCutoff(now time.Time, days int) time.Time {
	days = clampTrashRetentionDays(days)
	return now.Add(-time.Duration(days) * 24 * time.Hour)
}

// SweepExpiredTrash はゴミ箱の期限切れセッションを物理削除する（第3期・起動時専用）。
//
// trash_retention_days が 0 以下（無効）なら何もしない。期限を過ぎたルートだけを
// 対象にし、物理削除が 1 件以上発生したときだけ続けて VACUUM する（決定事項 10）。
// 起動時掃除はターン開始前に走るため、実行中ターンの確認はしない。
// 失敗しても起動は止めず、呼び出し側（wiring.go）が警告としてログに残す。
// 手動メンテナンス（Maintenance）とは経路を分け、全件対象にはしない。
func (s *Service) SweepExpiredTrash(ctx context.Context) (session.PurgeResult, error) {
	s.mu.RLock()
	days := s.cfg.SessionRetention.TrashRetentionDays
	s.mu.RUnlock()
	if days <= 0 {
		return session.PurgeResult{}, nil
	}
	now := time.Now()
	before := trashRetentionCutoff(now, days)
	// 安全側の確認: 基準が現在以降なら期限切れは無いものとして扱う。
	if !before.Before(now) {
		return session.PurgeResult{}, nil
	}
	purged, err := s.sessions.PurgeTrash(ctx, before)
	if err != nil {
		return purged, err
	}
	// 個別の失敗は件数だけを返し、詳細はログへ残す。
	for _, warning := range purged.Warnings {
		s.logger.Warn("ゴミ箱の自動物理削除で問題がありました", "detail", warning)
	}
	if purged.Sessions > 0 {
		s.logger.Info("ゴミ箱の期限切れセッションを物理削除しました",
			"sessions", purged.Sessions, "orphans", purged.Orphans)
		// VACUUM の前に WAL を本体へ書き戻す。VACUUM の失敗で削除自体を失敗扱いに
		// しない（物理削除は完了しており、データは失われない）。
		if err := db.Checkpoint(ctx, s.repos.DB); err != nil {
			s.logger.Warn("ゴミ箱の自動物理削除後のチェックポイントに失敗しました", "error", err)
		} else if err := compactDB(ctx, s.repos.DB); err != nil {
			s.logger.Warn("ゴミ箱の自動物理削除後のコンパクションに失敗しました", "error", err)
		}
	}
	return purged, nil
}

// MaintenanceStats はゴミ箱の片付けの事前表示に使う値を返す。
type MaintenanceStats struct {
	// TrashedSessions はゴミ箱にあるセッション数（子を除く）。
	TrashedSessions int
	// DBFileBytes は現在の DB ファイルのおおよその大きさ。
	DBFileBytes int64
	// Retention は現在のセッション保持設定。
	Retention config.SessionRetentionConfig
}

// MaintenanceStats は画面表示用の統計を返す。
func (s *Service) MaintenanceStats(ctx context.Context) (MaintenanceStats, error) {
	stats, err := db.ReadStats(ctx, s.repos.DB)
	if err != nil {
		return MaintenanceStats{}, err
	}
	// deleted_at は未来にならないため、現在時刻を上限にすれば削除済みをすべて拾える。
	trashed, err := s.repos.Sessions.CountPurgeable(ctx, session.AllTrashBefore(time.Now()))
	if err != nil {
		return MaintenanceStats{}, err
	}
	s.mu.RLock()
	retention := s.cfg.SessionRetention
	s.mu.RUnlock()
	return MaintenanceStats{
		TrashedSessions: trashed,
		DBFileBytes:     stats.FileBytes(),
		Retention:       retention,
	}, nil
}
