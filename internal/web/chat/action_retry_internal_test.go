package chat

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
)

func TestActionRunErrorContainingStopWordIsNotStopped(t *testing.T) {
	home := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgValue := config.Defaults(home)
	cfg := &cfgValue
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	manager, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	parent, err := manager.Create(t.Context(), session.CreateInput{CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3"})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	ephemeral, err := manager.Create(t.Context(), session.CreateInput{CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	ended := now.Add(time.Second)
	reason := "モデル応答に「停止」という語が含まれて失敗しました"
	if err := repos.Turns.Create(t.Context(), repository.Turn{
		ID: "turn-error-stop-word", SessionID: ephemeral.ID(), Seq: 1, Status: repository.TurnError,
		Error: &reason, CostKnown: true, StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if err := repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act-error-stop-word", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(),
		TurnID: "turn-error-stop-word", Action: ActionGitStatus, Title: "エラー", Status: repository.ActionRunRunning,
		CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	service := &Service{repos: repos, logger: logger}
	action, err := repos.ActionRuns.Get(t.Context(), "act-error-stop-word")
	if err != nil {
		t.Fatalf("実行レコードの取得に失敗しました: %v", err)
	}
	if err := service.finishActionRunForRecord(t.Context(), action); err != nil {
		t.Fatalf("結果の確定に失敗しました: %v", err)
	}
	action, err = repos.ActionRuns.Get(t.Context(), "act-error-stop-word")
	if err != nil || action.Status != repository.ActionRunFailed {
		t.Errorf("停止語を含むモデルエラーの状態 = %+v, %v", action, err)
	}
}

func TestEphemeralActionDeleteRetriesTrashFailure(t *testing.T) {
	home := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgValue := config.Defaults(home)
	cfg := &cfgValue
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	manager, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	parent, err := manager.Create(t.Context(), session.CreateInput{CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3"})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	ephemeral, err := manager.Create(t.Context(), session.CreateInput{CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	ended := now.Add(time.Second)
	if err := repos.Turns.Create(t.Context(), repository.Turn{
		ID: "turn-trash-retry", SessionID: ephemeral.ID(), Seq: 1, Status: repository.TurnReplied,
		CostKnown: true, StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if err := repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act-trash-retry", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(), TurnID: "turn-trash-retry",
		Action: ActionGitStatus, Title: "削除再試行", Status: repository.ActionRunRunning, CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	runs := run.New(run.Options{Base: context.Background(), MaxConcurrent: 1, Logger: logger})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
	})
	service, err := New(Options{Config: cfg, Sessions: manager, Repos: repos, Models: provider.NewModelsStoreDB(database), Runs: runs, Logger: logger})
	if err != nil {
		t.Fatalf("Service の作成に失敗しました: %v", err)
	}
	service.actionRetryBaseDelay = 5 * time.Millisecond
	service.RequestSessionDelete(ephemeral.ID())
	trashPath := filepath.Join(home, "trash")
	if err := os.WriteFile(trashPath, []byte("block directory creation"), 0o600); err != nil {
		t.Fatalf("削除失敗用のファイル作成に失敗しました: %v", err)
	}
	service.OnRunFinish()(ephemeral.ID())
	// 結果は確定しても Trash 失敗なら予約が残り、セッションも残る。
	deadline := time.Now().Add(5 * time.Second)
	for {
		action, actionErr := repos.ActionRuns.Get(t.Context(), "act-trash-retry")
		if actionErr != nil {
			t.Fatalf("実行レコードの取得に失敗しました: %v", actionErr)
		}
		if action.Status == repository.ActionRunCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("結果の確定を待てませんでした")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !service.hasDeleteRequest(ephemeral.ID()) {
		t.Fatal("Trash 失敗時に削除予約が消えました")
	}
	if record, err := repos.Sessions.Get(t.Context(), ephemeral.ID()); err != nil || record.DeletedAt != nil {
		t.Fatalf("Trash 失敗時にセッションが削除されました: %+v, %v", record, err)
	}
	if err := os.Remove(trashPath); err != nil {
		t.Fatalf("削除失敗用のファイル除去に失敗しました: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for {
		record, err := repos.Sessions.Get(t.Context(), ephemeral.ID())
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Trash の再試行が完了しませんでした")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if service.hasDeleteRequest(ephemeral.ID()) {
		t.Fatal("Trash 再試行の成功後も削除予約が残っています")
	}
}

func TestEphemeralActionDeleteRetriesResultFinalization(t *testing.T) {
	home := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgValue := config.Defaults(home)
	cfg := &cfgValue
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	manager, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	parent, err := manager.Create(t.Context(), session.CreateInput{CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3"})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	ephemeral, err := manager.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	ended := now.Add(time.Second)
	if err := repos.Turns.Create(t.Context(), repository.Turn{
		ID: "turn-retry", SessionID: ephemeral.ID(), Seq: 1, Status: repository.TurnReplied,
		CostKnown: true, StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	turnID := "turn-retry"
	if _, err := repos.Messages.Create(t.Context(), repository.Message{
		SessionID: ephemeral.ID(), TurnID: &turnID, Seq: 0, Role: "assistant", Content: "結果", CreatedAt: now,
	}); err != nil {
		t.Fatalf("結果メッセージの作成に失敗しました: %v", err)
	}
	if err := repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act-retry", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(), TurnID: turnID,
		Action: ActionGitStatus, Title: "再試行", Status: repository.ActionRunRunning, CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	runs := run.New(run.Options{Base: context.Background(), MaxConcurrent: 1, Logger: logger})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
	})
	service, err := New(Options{
		Config: cfg, Sessions: manager, Repos: repos, Models: provider.NewModelsStoreDB(database), Runs: runs, Logger: logger,
	})
	if err != nil {
		t.Fatalf("Service の作成に失敗しました: %v", err)
	}
	service.actionRetryBaseDelay = time.Millisecond
	service.RequestSessionDelete(ephemeral.ID())
	// 初回の UPDATE だけを失敗させる。再試行では同じ結果を保存できる。
	if _, err := database.ExecContext(t.Context(), `CREATE TRIGGER fail_action_finish_once
		BEFORE UPDATE ON action_runs WHEN OLD.id = 'act-retry' AND OLD.status = 'running'
		BEGIN SELECT RAISE(ABORT, 'forced finish failure'); END`); err != nil {
		t.Fatalf("失敗用トリガーの作成に失敗しました: %v", err)
	}
	service.OnRunFinish()(ephemeral.ID())
	if !service.hasDeleteRequest(ephemeral.ID()) {
		t.Fatal("確定失敗時に削除予約が消えました")
	}
	if record, err := repos.Sessions.Get(t.Context(), ephemeral.ID()); err != nil || record.DeletedAt != nil {
		t.Fatalf("確定失敗時にセッションが削除されました: %+v, %v", record, err)
	}
	if _, err := database.ExecContext(t.Context(), "DROP TRIGGER fail_action_finish_once"); err != nil {
		t.Fatalf("失敗用トリガーの削除に失敗しました: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		record, err := repos.Sessions.Get(t.Context(), ephemeral.ID())
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		action, actionErr := repos.ActionRuns.Get(t.Context(), "act-retry")
		if actionErr != nil {
			t.Fatalf("実行レコードの取得に失敗しました: %v", actionErr)
		}
		if record.DeletedAt != nil && action.Status == repository.ActionRunCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("再試行が完了しませんでした: session=%+v action=%+v", record, action)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if service.hasDeleteRequest(ephemeral.ID()) {
		t.Fatal("削除成功後も削除予約が残っています")
	}
}
