package db

import (
	"context"
	"database/sql"
	"fmt"
)

// Stats は DB ファイルの使用量の目安。
type Stats struct {
	// PageCount は使用中のページ数（free を含む）。
	PageCount int64
	// FreePages は freelist にある未使用ページ数。
	FreePages int64
	// PageSize はページのバイト数。
	PageSize int64
}

// FileBytes は DB ファイルのおおよその大きさを返す。
func (s Stats) FileBytes() int64 { return s.PageCount * s.PageSize }

// Stats は page_count / freelist_count / page_size を読む。
func ReadStats(ctx context.Context, database *sql.DB) (Stats, error) {
	var stats Stats
	queries := []struct {
		label string
		query string
		dest  *int64
	}{
		{"ページ数", "PRAGMA page_count", &stats.PageCount},
		{"未使用ページ数", "PRAGMA freelist_count", &stats.FreePages},
		{"ページサイズ", "PRAGMA page_size", &stats.PageSize},
	}
	for _, item := range queries {
		if err := database.QueryRowContext(ctx, item.query).Scan(item.dest); err != nil {
			return Stats{}, fmt.Errorf("%sの取得に失敗しました: %w", item.label, err)
		}
	}
	return stats, nil
}

// Checkpoint は WAL の内容を本体へ書き戻し、WAL ファイルを切り詰める。
func Checkpoint(ctx context.Context, database *sql.DB) error {
	if _, err := database.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("WAL のチェックポイントに失敗しました: %w", err)
	}
	return nil
}

// Compact は VACUUM で未使用ページを解放し、ファイルを詰める。
//
// VACUUM は実行中に DB 全体を書き直すため、他の書き込みが無いときに呼ぶ。
// WAL モードでもプール越しに実行できることは確認済み（SQLite が内部で排他を取る）。
func Compact(ctx context.Context, database *sql.DB) error {
	if _, err := database.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("DB のコンパクションに失敗しました: %w", err)
	}
	return nil
}
