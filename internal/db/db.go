// Package db は SQLite の接続・トランザクション・埋め込みマイグレーションを担う。
//
// PRAGMA は DSN の `_pragma` で指定し、プールが開くすべての接続へ適用する。
// 一度だけ Exec する実装にしない（database/sql は接続を再利用するため）。
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // SQLite ドライバの登録
)

const (
	// TimeLayout は DB に保存する日時の形式（UTC・ミリ秒）。
	TimeLayout = "2006-01-02T15:04:05.000Z"

	// DriverName は database/sql に登録されるドライバ名。
	DriverName = "sqlite"
	// BusyTimeoutMS は書き込みロックの待機時間（ミリ秒）。
	BusyTimeoutMS = 5000
	// MaxOpenConns は接続プールの上限。SQLite は単一ライタなので小さく保つ。
	MaxOpenConns = 4
	// pingTimeout は起動時の疎通確認のタイムアウト。
	pingTimeout = 5 * time.Second
	// dirPerm は DB ディレクトリの作成時のパーミッション。
	dirPerm = 0o700
)

// Open は SQLite のファイルを開き、必要な PRAGMA を全接続へ適用する。
// 親ディレクトリが無ければ 0700 で作成する。
func Open(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("DB パスの解決に失敗しました: %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), dirPerm); err != nil {
		return nil, fmt.Errorf("DB ディレクトリの作成に失敗しました: %s: %w", filepath.Dir(abs), err)
	}

	database, err := sql.Open(DriverName, dsn(abs))
	if err != nil {
		return nil, fmt.Errorf("DB のオープンに失敗しました: %s: %w", abs, err)
	}
	database.SetMaxOpenConns(MaxOpenConns)
	database.SetMaxIdleConns(MaxOpenConns)

	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err := database.PingContext(ctx); err != nil {
		if closeErr := database.Close(); closeErr != nil {
			return nil, errors.Join(
				fmt.Errorf("DB の疎通確認に失敗しました: %w", err),
				fmt.Errorf("DB のクローズに失敗しました: %w", closeErr),
			)
		}
		return nil, fmt.Errorf("DB の疎通確認に失敗しました: %w", err)
	}
	return database, nil
}

// dsn はファイルパスから modernc.org/sqlite の DSN を組み立てる。
func dsn(absPath string) string {
	escaped := (&url.URL{Path: filepath.ToSlash(absPath)}).EscapedPath()
	return "file:" + escaped + "?" +
		"_pragma=foreign_keys(1)" +
		fmt.Sprintf("&_pragma=busy_timeout(%d)", BusyTimeoutMS) +
		"&_pragma=journal_mode(WAL)"
}

// WithTx は fn をトランザクション内で実行し、エラー時はロールバックする。
// fn のエラーはそのまま返し、コミット・ロールバックの失敗は元のエラーに連結する。
func WithTx(ctx context.Context, database *sql.DB, fn func(*sql.Tx) error) (err error) {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("トランザクションの開始に失敗しました: %w", err)
	}
	defer func() {
		// Commit 済みなら ErrTxDone になるため、それ以外の失敗のみ連結する。
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("トランザクションのロールバックに失敗しました: %w", rollbackErr))
		}
	}()

	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("トランザクションのコミットに失敗しました: %w", err)
	}
	return nil
}

// FormatTime は DB 保存用の日時文字列（UTC・ミリ秒）を返す。
func FormatTime(t time.Time) string {
	return t.UTC().Format(TimeLayout)
}

// ParseTime は DB に保存された日時文字列を time.Time へ変換する。
func ParseTime(value string) (time.Time, error) {
	t, err := time.Parse(TimeLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("日時の解析に失敗しました: %q: %w", value, err)
	}
	return t, nil
}
