package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/web/chat"
)

// TestSaveRetentionRespondsWithTrashItems は保持設定の保存応答に、
// 保存後の保持設定で計算し直したゴミ箱一覧（予定日付き）が含まれることを固定する。
//
// 画面は保存応答の trash_items で予定日表示を即時に追従させる（決定事項 11）。
func TestSaveRetentionRespondsWithTrashItems(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	sessions, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	created, err := sessions.Create(context.Background(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3", Title: "ゴミ箱の1件",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	deletedAt := time.Date(2026, 1, 2, 6, 4, 0, 0, time.UTC)
	if err := repos.Sessions.Trash(context.Background(), created.ID(), deletedAt); err != nil {
		t.Fatalf("Trash に失敗しました: %v", err)
	}
	runs := run.New(run.Options{Base: context.Background(), Logger: logger})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
	})
	service, err := chat.New(chat.Options{
		Config: cfg, Sessions: sessions, Repos: repos,
		Models: provider.NewModelsStoreDB(database), Runs: runs, Logger: logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	options := NewOptions(nil, nil, service, nil)

	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/options/maintenance/retention",
		strings.NewReader(`{"max_sessions_per_cwd":10,"trash_retention_days":7}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if err := options.SaveRetention(c); err != nil {
		t.Fatalf("SaveRetention が失敗しました: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var body optionsRetentionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON の復号に失敗しました: %v (body=%s)", err, rec.Body.String())
	}
	if body.Retention.TrashRetentionDays != 7 {
		t.Errorf("retention.trash_retention_days = %d, want 7", body.Retention.TrashRetentionDays)
	}
	if len(body.TrashItems) != 1 {
		t.Fatalf("trash_items の件数 = %d, want 1", len(body.TrashItems))
	}
	wantAuto := deletedAt.Add(7 * 24 * time.Hour).In(time.Local).Format("2006-01-02 15:04")
	if body.TrashItems[0].AutoDeleteLabel != wantAuto {
		t.Errorf("auto_delete_label = %q, want %q（保存後の 7 日で計算）",
			body.TrashItems[0].AutoDeleteLabel, wantAuto)
	}
	if body.TrashTotal != 1 || body.TrashOffset != 0 || body.HasMore {
		t.Errorf("trash_total/offset/has_more = %d/%d/%v, want 1/0/false",
			body.TrashTotal, body.TrashOffset, body.HasMore)
	}
}
