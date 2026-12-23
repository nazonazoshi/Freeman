package db_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/db"
)

// testTime は DB に保存する日時のテスト値。
func testTime() time.Time {
	return time.Date(2026, 12, 12, 1, 2, 3, 456_000_000, time.UTC)
}

// openTestDB は一時ファイルの SQLite を開き、テスト終了時に閉じる。
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "freeman.sqlite"))
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestOpenAppliesPragmasToEveryConnection(t *testing.T) {
	database := openTestDB(t)
	ctx := t.Context()

	conns := make([]*sql.Conn, 0, db.MaxOpenConns)
	for range db.MaxOpenConns {
		conn, err := database.Conn(ctx)
		if err != nil {
			t.Fatalf("接続の取得に失敗しました: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		conns = append(conns, conn)
	}

	for i, conn := range conns {
		var foreignKeys int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
			t.Fatalf("接続 %d の foreign_keys を読めません: %v", i, err)
		}
		if foreignKeys != 1 {
			t.Errorf("接続 %d の foreign_keys = %d, want 1", i, foreignKeys)
		}

		var busyTimeout int
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
			t.Fatalf("接続 %d の busy_timeout を読めません: %v", i, err)
		}
		if busyTimeout != db.BusyTimeoutMS {
			t.Errorf("接続 %d の busy_timeout = %d, want %d", i, busyTimeout, db.BusyTimeoutMS)
		}

		var journalMode string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("接続 %d の journal_mode を読めません: %v", i, err)
		}
		if journalMode != "wal" {
			t.Errorf("接続 %d の journal_mode = %q, want wal", i, journalMode)
		}
	}
}

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	database := openTestDB(t)
	ctx := t.Context()

	for range 2 {
		if err := db.Migrate(ctx, database); err != nil {
			t.Fatalf("Migrate が失敗しました: %v", err)
		}
	}

	for _, table := range []string{"sessions", "turns", "messages", "attachments", "action_runs", "schema_migrations"} {
		var name string
		err := database.QueryRowContext(ctx,
			"SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name)
		if err != nil {
			t.Errorf("テーブル %s がありません: %v", table, err)
		}
	}
	for _, index := range []string{
		"idx_sessions_updated", "idx_messages_session_seq", "idx_attachments_session",
		"idx_sessions_parent", "idx_subagent_runs_parent", "idx_subagent_runs_child", "idx_subagent_runs_unnotified",
		"idx_action_runs_parent", "idx_action_runs_session",
	} {
		var name string
		err := database.QueryRowContext(ctx,
			"SELECT name FROM sqlite_master WHERE type = 'index' AND name = ?", index).Scan(&name)
		if err != nil {
			t.Errorf("索引 %s がありません: %v", index, err)
		}
	}

	var applied int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&applied); err != nil {
		t.Fatalf("schema_migrations の読み込みに失敗しました: %v", err)
	}
	if applied != 1 {
		t.Errorf("適用済みマイグレーション数 = %d, want 1", applied)
	}
	// models.vision_supported がある。
	var visionColumns int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('models') WHERE name = 'vision_supported'").Scan(&visionColumns); err != nil {
		t.Fatalf("models.vision_supported の確認に失敗しました: %v", err)
	}
	if visionColumns != 1 {
		t.Errorf("models.vision_supported がありません: count=%d", visionColumns)
	}
	// 設定・モデルカタログ・MCP キャッシュ・冪等キーのテーブルがある。
	for _, table := range []string{"config", "provider_models", "models", "mcp_cache_servers", "mcp_cache_tools", "api_idempotency"} {
		var name string
		err := database.QueryRowContext(ctx,
			"SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name)
		if err != nil {
			t.Errorf("テーブル %s がありません: %v", table, err)
		}
	}
	// config_snapshot がある（セッション設定スナップショットの DB 保存）。
	var snapshotColumns int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name = 'config_snapshot'").
		Scan(&snapshotColumns); err != nil {
		t.Fatalf("sessions の列を読めません: %v", err)
	}
	if snapshotColumns != 1 {
		t.Error("sessions.config_snapshot がありません")
	}

	// context_tokens がある（R-STS-4）。
	var contextColumns int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('turns') WHERE name = 'context_tokens'").
		Scan(&contextColumns); err != nil {
		t.Fatalf("turns の列を読めません: %v", err)
	}
	if contextColumns != 1 {
		t.Error("turns.context_tokens がありません")
	}
	// context_window がある（ターン実行時の文脈長）。
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('turns') WHERE name = 'context_window'").
		Scan(&contextColumns); err != nil {
		t.Fatalf("turns の列を読めません: %v", err)
	}
	if contextColumns != 1 {
		t.Error("turns.context_window がありません")
	}

	// last_prompt_tokens / last_cached_tokens がある（フッターのキャッシュ表示用）。
	for _, column := range []string{"last_prompt_tokens", "last_cached_tokens"} {
		var columns int
		if err := database.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info('turns') WHERE name = ?", column).
			Scan(&columns); err != nil {
			t.Fatalf("turns の列を読めません: %v", err)
		}
		if columns != 1 {
			t.Errorf("turns.%s がありません", column)
		}
	}

	// duration_ms がある（ツール実行時間の表示用）。
	var durationColumns int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name = 'duration_ms'").
		Scan(&durationColumns); err != nil {
		t.Fatalf("messages の列を読めません: %v", err)
	}
	if durationColumns != 1 {
		t.Error("messages.duration_ms がありません")
	}

	// started_at / ended_at がある（ツール開始・終了時刻の表示用）。
	for _, column := range []string{"started_at", "ended_at"} {
		var timeColumns int
		if err := database.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name = ?", column).
			Scan(&timeColumns); err != nil {
			t.Fatalf("messages の列を読めません: %v", err)
		}
		if timeColumns != 1 {
			t.Errorf("messages.%s がありません", column)
		}
	}

	// サブエージェントの列とテーブルがある（仕様書 §6）。
	// async 列がある（第2期の async 実行の区別）。
	for _, column := range []string{"kind", "parent_id", "parent_turn_id", "preset"} {
		var columns int
		if err := database.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name = ?", column).
			Scan(&columns); err != nil {
			t.Fatalf("sessions の列を読めません: %v", err)
		}
		if columns != 1 {
			t.Errorf("sessions.%s がありません", column)
		}
	}
	var runs int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'subagent_runs'").
		Scan(&runs); err != nil {
		t.Fatalf("subagent_runs の有無を読めません: %v", err)
	}
	if runs != 1 {
		t.Error("subagent_runs テーブルがありません")
	}
	var asyncColumns int
	if err := database.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('subagent_runs') WHERE name = 'async'").
		Scan(&asyncColumns); err != nil {
		t.Fatalf("subagent_runs の列を読めません: %v", err)
	}
	if asyncColumns != 1 {
		t.Error("subagent_runs.async がありません")
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	database := openTestDB(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatalf("Migrate が失敗しました: %v", err)
	}

	now := db.FormatTime(testTime())
	if _, err := database.ExecContext(ctx,
		`INSERT INTO turns (id, session_id, seq, user_text, status, started_at)
		 VALUES ('turn-1', 'missing-session', 1, 'x', 'running', ?)`, now); err == nil {
		t.Fatal("存在しないセッションへのターン挿入が成功しました")
	}

	if _, err := database.ExecContext(ctx,
		`INSERT INTO sessions (id, cwd, provider, model, created_at, updated_at)
		 VALUES ('s1', '/tmp', 'opencode-go', 'm', ?, ?)`, now, now); err != nil {
		t.Fatalf("セッションの挿入に失敗しました: %v", err)
	}
	if _, err := database.ExecContext(ctx,
		`INSERT INTO turns (id, session_id, seq, user_text, status, started_at)
		 VALUES ('turn-1', 's1', 1, 'x', 'running', ?)`, now); err != nil {
		t.Fatalf("ターンの挿入に失敗しました: %v", err)
	}
	if _, err := database.ExecContext(ctx, "DELETE FROM sessions WHERE id = 's1'"); err != nil {
		t.Fatalf("セッションの削除に失敗しました: %v", err)
	}
	var turns int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM turns").Scan(&turns); err != nil {
		t.Fatalf("ターン数の取得に失敗しました: %v", err)
	}
	if turns != 0 {
		t.Errorf("ON DELETE CASCADE が効いていません: turns = %d", turns)
	}
}

func TestWithTxRollsBack(t *testing.T) {
	database := openTestDB(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatalf("Migrate が失敗しました: %v", err)
	}

	wantErr := sql.ErrTxDone
	err := db.WithTx(ctx, database, func(tx *sql.Tx) error {
		now := db.FormatTime(testTime())
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions (id, cwd, provider, model, created_at, updated_at)
			 VALUES ('s1', '/tmp', 'p', 'm', ?, ?)`, now, now); err != nil {
			return err
		}
		return wantErr
	})
	if err == nil {
		t.Fatal("WithTx がエラーを返しませんでした")
	}
	var count int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&count); err != nil {
		t.Fatalf("セッション数の取得に失敗しました: %v", err)
	}
	if count != 0 {
		t.Errorf("ロールバックされていません: sessions = %d", count)
	}
}

// TestTurnsUniqueSessionSeq は、同一セッション内の seq の重複挿入が
// UNIQUE(session_id, seq) で拒否されることを確認する。
// 異なるセッションでは同じ seq を使えることも併せて確認する。
func TestTurnsUniqueSessionSeq(t *testing.T) {
	database := openTestDB(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatalf("Migrate が失敗しました: %v", err)
	}

	now := db.FormatTime(testTime())
	insertTurn := func(id, sessionID string, seq int) error {
		_, err := database.ExecContext(ctx,
			`INSERT INTO turns (id, session_id, seq, user_text, status, started_at)
			 VALUES (?, ?, ?, 'x', 'running', ?)`, id, sessionID, seq, now)
		return err
	}
	for _, sessionID := range []string{"s1", "s2"} {
		if _, err := database.ExecContext(ctx,
			`INSERT INTO sessions (id, cwd, provider, model, created_at, updated_at)
			 VALUES (?, '/tmp', 'p', 'm', ?, ?)`, sessionID, now, now); err != nil {
			t.Fatalf("セッション %s の挿入に失敗しました: %v", sessionID, err)
		}
	}

	if err := insertTurn("turn-1", "s1", 1); err != nil {
		t.Fatalf("1 件目のターンの挿入に失敗しました: %v", err)
	}
	if err := insertTurn("turn-2", "s1", 1); err == nil {
		t.Fatal("同一セッション・同一 seq の重複挿入が成功しました")
	}
	if err := insertTurn("turn-3", "s1", 2); err != nil {
		t.Fatalf("同セッションの異なる seq の挿入に失敗しました: %v", err)
	}
	if err := insertTurn("turn-4", "s2", 1); err != nil {
		t.Fatalf("別セッションの同じ seq の挿入に失敗しました: %v", err)
	}
}
