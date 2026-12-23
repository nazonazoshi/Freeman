package handler

import (
	"context"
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
	"freeman/internal/web/markdown"
	"freeman/internal/web/middleware"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestSessionsShowSetsVaryAcceptAndNoStoreForJSON は GET /sessions/:id が HTML / JSON の両応答に
// Vary: Accept を付け、JSON 応答には Cache-Control: no-store を付けることを固定する。
func TestSessionsShowSetsVaryAcceptAndNoStoreForJSON(t *testing.T) {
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
	sess, err := sessions.Create(context.Background(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "m1", Title: "キャッシュ検証用",
	})
	if err != nil {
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
	// 本番と同じく NoStore ミドルウェアを通す。HTML 側の no-store はここで付く。
	e.Use(middleware.NoStore)
	e.GET("/sessions/:id", NewSessions(renderer, markdown.New(), service).Show)

	t.Run("JSON応答", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+sess.ID(), nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}
		if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept") {
			t.Errorf("Vary = %q, want Accept を含むこと", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})

	t.Run("HTML応答", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+sess.ID(), nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}
		if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept") {
			t.Errorf("Vary = %q, want Accept を含むこと", got)
		}
		// HTML もキャッシュされると古い DOM が復元されるため no-store を固定する。
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})
}

// TestIsJSONRequest は Accept の並び順や q 値で HTML / JSON を出し分けることを固定する。
func TestIsJSONRequest(t *testing.T) {
	tests := []struct {
		name   string
		accept string
		want   bool
	}{
		{"JSONのみ", "application/json", true},
		{"JSONとHTML同列", "text/html,application/json", true},
		{"HTMLが既定でJSONがq付き", "text/html,application/xhtml+xml,application/json;q=0.9", false},
		{"HTMLがJSONより優先", "text/html,application/json;q=0.8", false},
		{"JSONがHTMLより優先", "text/html;q=0.5,application/json", true},
		{"HTMLのみ", "text/html,application/xhtml+xml", false},
		{"Acceptなし", "", false},
		{"ワイルドカードのみ", "*/*", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/sessions/x", nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			c := echo.New().NewContext(req, httptest.NewRecorder())
			if got := isJSONRequest(c); got != tt.want {
				t.Errorf("isJSONRequest(%q) = %v, want %v", tt.accept, got, tt.want)
			}
		})
	}
}
