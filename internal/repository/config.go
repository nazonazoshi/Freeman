package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"freeman/internal/db"
)

// Config は config テーブルへの読み書きを担う。
//
// 画面から変更する利用者設定（既定プロバイダ、システムプロンプト追記、
// サブエージェントプリセット、MCPサーバの有効／無効、プロバイダのAPIキー暗号文など）を
// キーバリューで保持する。値の形式（暗号化済み文字列 / JSON / 素の文字列）はキーごとに決まる。
type Config struct {
	db Execer
}

// Get はキーの値を返す。存在しなければ ok=false。
func (r *Config) Get(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := r.db.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("設定 %s の取得に失敗しました: %w", key, err)
	}
	return value, true, nil
}

// GetAll は全キーの値を map で返す。
func (r *Config) GetAll(ctx context.Context) (map[string]string, error) {
	entries, err := queryAll(ctx, r.db, "設定",
		"SELECT key, value FROM config ORDER BY key", nil, 0,
		func(row scanner) (configEntry, error) {
			var entry configEntry
			if err := row.Scan(&entry.key, &entry.value); err != nil {
				return entry, scanError(err)
			}
			return entry, nil
		})
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		values[entry.key] = entry.value
	}
	return values, nil
}

// configEntry は GetAll の1行。
type configEntry struct {
	key   string
	value string
}

// Set はキーの値を上書き（無ければ挿入）する。
func (r *Config) Set(ctx context.Context, key, value string, updatedAt time.Time) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO config (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, db.FormatTime(updatedAt))
	if err != nil {
		return fmt.Errorf("設定 %s の保存に失敗しました: %w", key, err)
	}
	return nil
}

// Delete はキーを削除する。存在しなければ成功として扱う。
func (r *Config) Delete(ctx context.Context, key string) error {
	_, err := r.db.ExecContext(ctx, "DELETE FROM config WHERE key = ?", key)
	if err != nil {
		return fmt.Errorf("設定 %s の削除に失敗しました: %w", key, err)
	}
	return nil
}
