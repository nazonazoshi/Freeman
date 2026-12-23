package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

type canceledNoteChat struct{}

func (canceledNoteChat) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, errors.New("このテストではモデル呼び出しを行いません")
}

func (canceledNoteChat) Models(context.Context) ([]provider.Model, error) {
	return nil, nil
}

func TestAppendNoteCancelFinalizesTurn(t *testing.T) {
	cfg := config.Defaults(t.TempDir())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}

	repos := repository.New(database)
	manager, err := session.NewManager(&cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	target, err := manager.Create(t.Context(), session.CreateInput{
		CWD:      t.TempDir(),
		Provider: "opencode-go",
		Model:    "test-model",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	a, err := New(Options{
		Session: target,
		Chat:    canceledNoteChat{},
		Config:  &cfg,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	turn, err := target.StartTurn(t.Context(), transcript.TextContent("停止テスト"))
	if err != nil {
		t.Fatalf("ターンの開始に失敗しました: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, ok := a.appendNote(ctx, turn.ID, harnessText("停止中"), turnUsage{})
	if ok {
		t.Fatal("キャンセル済み context のノート追記が成功しました")
	}
	if !result.finished {
		t.Fatal("中断結果がターン確定済みになっていません")
	}
	if result.Status != repository.TurnError {
		t.Errorf("中断 Status = %s, want error", result.Status)
	}

	stored, err := repos.Turns.Get(t.Context(), turn.ID)
	if err != nil {
		t.Fatalf("ターンの読み込みに失敗しました: %v", err)
	}
	if stored.Status == repository.TurnRunning {
		t.Error("キャンセル後にターンが running のまま残っています")
	}
}
