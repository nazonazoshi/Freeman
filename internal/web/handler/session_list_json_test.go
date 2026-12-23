package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	"freeman/internal/web/markdown"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestListJSONReturnsGroups は GET /session-list が JSON で groups を返すことを固定する
// （トップページの SSE 受けての再取得。P1-2 で断片 HTML から JSON へ移行）。
func TestListJSONReturnsGroups(t *testing.T) {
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
	cwd := t.TempDir()
	if _, err := sessions.Create(context.Background(), session.CreateInput{
		CWD: cwd, Provider: "opencode-go", Model: "m1", Title: "一覧テスト用",
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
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
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("レンダラの作成に失敗しました: %v", err)
	}
	e := echo.New()
	e.GET("/session-list", NewSessions(renderer, markdown.New(), service).ListJSON)
	req := httptest.NewRequest(http.MethodGet, "/session-list", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" && ct != "application/json; charset=UTF-8" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		Groups []topGroupDTO `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON の復号に失敗しました: %v (body=%s)", err, rec.Body.String())
	}
	if len(body.Groups) != 1 {
		t.Fatalf("グループ数 = %d, want 1: %s", len(body.Groups), rec.Body.String())
	}
	group := body.Groups[0]
	if group.Path != cwd || !group.HasPath {
		t.Errorf("グループ = %+v, want path=%q has_path=true", group, cwd)
	}
	if len(group.Rows) != 1 {
		t.Fatalf("行数 = %d, want 1", len(group.Rows))
	}
	row := group.Rows[0]
	if row.Title != "一覧テスト用" || row.Running {
		t.Errorf("行 = %+v", row)
	}
	if row.Children == nil {
		t.Error("children は空配列で返ること（null ではない）")
	}
}
