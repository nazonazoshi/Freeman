package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// migrationsFS は埋め込み SQL マイグレーション。ファイル名は NNNN_name.sql。
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// schemaMigrationsDDL はマイグレーション管理テーブル。
const schemaMigrationsDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    applied_at TEXT NOT NULL
)`

// migration は 1 件のマイグレーション。
type migration struct {
	version int
	name    string
	body    string
}

// Migrate は未適用のマイグレーションを昇順で適用する。
// 各マイグレーションは schema_migrations への記録と同一トランザクションで実行する。
func Migrate(ctx context.Context, database *sql.DB) error {
	if _, err := database.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return fmt.Errorf("schema_migrations の作成に失敗しました: %w", err)
	}

	applied, err := appliedMigrations(ctx, database)
	if err != nil {
		return err
	}
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}

	for _, m := range migrations {
		if applied.contains(m) {
			continue
		}
		if err := applyMigration(ctx, database, m); err != nil {
			return err
		}
	}
	return nil
}

// appliedState は適用済みマイグレーションの識別情報。
// バージョン番号は振り直されることがあるため、名前も保持する。
type appliedState struct {
	versions map[int]struct{}
	names    map[string]struct{}
}

// contains は m が適用済みかを判定する。
// 同じマイグレーションが番号だけ変えて再登録された場合（番号の振り直し）でも
// 再適用しないよう、バージョンに加えて名前でも照合する。
func (a appliedState) contains(m migration) bool {
	if _, ok := a.versions[m.version]; ok {
		return true
	}
	_, ok := a.names[m.name]
	return ok
}

// appliedMigrations は適用済みのバージョンと名前を返す。
func appliedMigrations(ctx context.Context, database *sql.DB) (applied appliedState, err error) {
	rows, err := database.QueryContext(ctx, "SELECT version, name FROM schema_migrations")
	if err != nil {
		return applied, fmt.Errorf("schema_migrations の読み込みに失敗しました: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("schema_migrations のクローズに失敗しました: %w", closeErr))
		}
	}()

	applied = appliedState{versions: make(map[int]struct{}), names: make(map[string]struct{})}
	for rows.Next() {
		var version int
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			return applied, fmt.Errorf("schema_migrations の読み込みに失敗しました: %w", err)
		}
		applied.versions[version] = struct{}{}
		applied.names[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return applied, fmt.Errorf("schema_migrations の読み込みに失敗しました: %w", err)
	}
	return applied, nil
}

// applyMigration は 1 件のマイグレーションをトランザクションで適用する。
func applyMigration(ctx context.Context, database *sql.DB, m migration) error {
	return WithTx(ctx, database, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, m.body); err != nil {
			return fmt.Errorf("マイグレーション %s の適用に失敗しました: %w", m.fileName(), err)
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.version, m.name, FormatTime(time.Now()))
		if err != nil {
			return fmt.Errorf("マイグレーション %s の記録に失敗しました: %w", m.fileName(), err)
		}
		return nil
	})
}

// fileName は埋め込み FS 上のファイル名を返す。
func (m migration) fileName() string {
	return fmt.Sprintf("%04d_%s.sql", m.version, m.name)
}

// loadMigrations は埋め込み SQL をバージョン昇順で返す。
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("マイグレーションの読み込みに失敗しました: %w", err)
	}

	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m, err := parseMigration(entry.Name())
		if err != nil {
			return nil, err
		}
		body, err := fs.ReadFile(migrationsFS, path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("マイグレーションの読み込みに失敗しました: %s: %w", entry.Name(), err)
		}
		m.body = string(body)
		migrations = append(migrations, m)
	}

	slices.SortFunc(migrations, func(a, b migration) int { return a.version - b.version })
	names := make(map[string]struct{}, len(migrations))
	for i, m := range migrations {
		if i > 0 && migrations[i-1].version == m.version {
			return nil, fmt.Errorf("マイグレーションのバージョンが重複しています: %d", m.version)
		}
		// 適用判定は名前でも行うため、名前の重複は許さない。
		if _, ok := names[m.name]; ok {
			return nil, fmt.Errorf("マイグレーションの名前が重複しています: %s", m.name)
		}
		names[m.name] = struct{}{}
	}
	return migrations, nil
}

// parseMigration はファイル名からバージョンと名前を取り出す。
func parseMigration(name string) (migration, error) {
	base, ok := strings.CutSuffix(name, ".sql")
	if !ok {
		return migration{}, fmt.Errorf("マイグレーションの拡張子が不正です: %s", name)
	}
	prefix, rest, ok := strings.Cut(base, "_")
	if !ok {
		return migration{}, fmt.Errorf("マイグレーションのファイル名が不正です: %s", name)
	}
	version, err := strconv.Atoi(prefix)
	if err != nil || version <= 0 {
		return migration{}, fmt.Errorf("マイグレーションのバージョンが不正です: %s", name)
	}
	if rest == "" {
		return migration{}, fmt.Errorf("マイグレーションの名前が空です: %s", name)
	}
	return migration{version: version, name: rest}, nil
}
