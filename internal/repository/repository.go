// Package repository は SQLite への読み書きを担う。
//
// SQL はこのパッケージに閉じ込め、上位層（session / web handler）は型だけを扱う。
// 存在しない行は ErrNotFound に正規化する。
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"freeman/internal/db"
)

// ErrNotFound は対象の行が存在しないことを表す。
var ErrNotFound = errors.New("対象のデータが見つかりません")

// Execer は *sql.DB と *sql.Tx の共通インターフェース。
// リポジトリはこれを通じて読み書きし、トランザクション内でも同じ実装を使える。
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Repos は各テーブルのリポジトリを束ねる。
type Repos struct {
	// DB はトランザクション開始に使う接続プール。WithTx で作った Repos では nil。
	DB           *sql.DB
	Sessions     *Sessions
	Turns        *Turns
	Messages     *Messages
	Attachments  *Attachments
	SubagentRuns *SubagentRuns
	ActionRuns   *ActionRuns
	Config       *Config
	Idempotency  *IdempotencyRows
}

// New は *sql.DB に束縛した Repos を返す。
func New(database *sql.DB) *Repos {
	return newRepos(database, database)
}

// WithTx は同一トランザクションへ束縛した Repos を返す。
func (r *Repos) WithTx(tx *sql.Tx) *Repos {
	return newRepos(tx, nil)
}

// newRepos は Execer に束縛した Repos を返す。
func newRepos(ex Execer, database *sql.DB) *Repos {
	return &Repos{
		DB:           database,
		Sessions:     &Sessions{db: ex},
		Turns:        &Turns{db: ex},
		Messages:     &Messages{db: ex},
		Attachments:  &Attachments{db: ex},
		SubagentRuns: &SubagentRuns{db: ex},
		ActionRuns:   &ActionRuns{db: ex},
		Config:       &Config{db: ex},
		Idempotency:  &IdempotencyRows{db: ex},
	}
}

// scanner は *sql.Row と *sql.Rows の共通インターフェース。
type scanner interface {
	Scan(dest ...any) error
}

// scanError は行の読み取りエラーを ErrNotFound へ正規化する。
func scanError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return fmt.Errorf("行の読み取りに失敗しました: %w", err)
}

// queryAll は全行を scan で変換して返す。
// rows のクローズと rows.Err() の確認をここへ閉じ込め、呼び出し側での取りこぼしを防ぐ。
func queryAll[T any](
	ctx context.Context, ex Execer, label, query string, args []any, capacity int,
	scan func(scanner) (T, error),
) (items []T, err error) {
	rows, err := ex.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%sの取得に失敗しました: %w", label, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("%sのクローズに失敗しました: %w", label, closeErr))
		}
	}()

	items = make([]T, 0, capacity)
	for rows.Next() {
		item, scanErr := scan(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%sの取得に失敗しました: %w", label, err)
	}
	return items, nil
}

// execUpdate は 1 行の更新・削除を実行し、対象が無ければ ErrNotFound を返す。
func execUpdate(ctx context.Context, ex Execer, label, query string, args ...any) error {
	res, err := ex.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%sの更新・削除に失敗しました: %w", label, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// stringPtr は NULL 可の列を *string へ変換する。
func stringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

// intPtr は NULL 可の整数列を *int へ変換する。
func intPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

// int64Ptr は NULL 可の整数列を *int64 へ変換する。
func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// floatPtr は NULL 可の実数列を *float64 へ変換する。
func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// parseTimePtr は NULL 可の日時列を *time.Time へ変換する。
func parseTimePtr(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	parsed, err := db.ParseTime(v.String)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// value は nil ポインタを SQL の NULL に変換する。
func value[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}
