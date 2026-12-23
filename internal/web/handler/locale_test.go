package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/agent"
	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/i18n"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/render"
	"freeman/web"
)

type localeTestEnv struct {
	service  *chat.Service
	repos    *repository.Repos
	renderer *render.Renderer
}

func newLocaleTestEnv(t *testing.T) *localeTestEnv {
	t.Helper()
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
	return &localeTestEnv{service: service, repos: repos, renderer: renderer}
}

func TestSaveLocaleEndpoint(t *testing.T) {
	env := newLocaleTestEnv(t)
	e := echo.New()
	options := NewOptions(env.renderer, markdown.New(), env.service, nil)
	e.POST("/options/config/locale", options.SaveLocale)

	do := func(body string) (int, *apperr.Error) {
		req := httptest.NewRequest(http.MethodPost, "/options/config/locale", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		err := options.SaveLocale(c)
		if err != nil {
			appErr, ok := errors.AsType[*apperr.Error](err)
			if !ok {
				t.Fatalf("エラー = %v, want *apperr.Error", err)
			}
			return appErr.Kind.Status(), appErr
		}
		return rec.Code, nil
	}

	// 正常系: en を保存し、DB とサービスへ反映される。
	status, appErr := do(`{"locale":"en"}`)
	if appErr != nil || status != http.StatusOK {
		t.Fatalf("POST locale=en = status %d, err %v", status, appErr)
	}
	if got := env.service.Locale(); got != i18n.LocaleEN {
		t.Fatalf("Locale = %s, want en", got)
	}
	value, ok, err := env.repos.Config.Get(t.Context(), config.KeyLocale)
	if err != nil || !ok || value != "en" {
		t.Fatalf("DB の %s = %q (ok=%v, err=%v), want en", config.KeyLocale, value, ok, err)
	}

	// 不正値は 422 で、保存済みの値を変えない。
	status, appErr = do(`{"locale":"fr"}`)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("POST locale=fr = status %d, want 422", status)
	}
	if appErr.Key != "options.config.language.invalid" {
		t.Errorf("不正値の Key = %q, want options.config.language.invalid", appErr.Key)
	}
	if got := env.service.Locale(); got != i18n.LocaleEN {
		t.Fatalf("不正値後の Locale = %s, want en", got)
	}
}

func TestLocaleRenderedTemplates(t *testing.T) {
	env := newLocaleTestEnv(t)
	if err := env.service.SetLocale(t.Context(), "en"); err != nil {
		t.Fatalf("SetLocale(en) に失敗しました: %v", err)
	}

	e := echo.New()
	e.GET("/", NewSessions(env.renderer, markdown.New(), env.service).Index)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d: %s", rec.Code, rec.Body.String())
	}
	html := rec.Body.String()
	for _, want := range []string{
		`<html lang="en"`,
		"Skip to main content",
		"Free-running agent",
		"Actions",
		"Options",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("TOP 画面の英語 HTML に %q がありません", want)
		}
	}

	// エラーページの文言も en になる。
	errorEcho := echo.New()
	errorEcho.HTTPErrorHandler = NewErrorHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), env.renderer, markdown.New()).
		WithLocale(env.service.Locale).Handle
	errorEcho.GET("/missing", func(*echo.Context) error {
		return apperr.New(apperr.KindNotFound, "", nil)
	})
	req = httptest.NewRequest(http.MethodGet, "/missing", nil)
	req.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	errorEcho.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /missing = %d, want 404", rec.Code)
	}
	html = rec.Body.String()
	for _, want := range []string{
		`<html lang="en"`,
		"Skip to main content",
		"Error (HTTP 404)",
		"Page not found.",
		"Back to list",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("エラーページの英語 HTML に %q がありません", want)
		}
	}
}

func TestLocaleDTOAndSessionMenuLabels(t *testing.T) {
	env := newLocaleTestEnv(t)
	if err := env.service.SetLocale(t.Context(), "en"); err != nil {
		t.Fatalf("SetLocale(en) に失敗しました: %v", err)
	}

	// top_dto の相対時刻ラベルが en になる。
	updatedAt := time.Now().Add(-3 * time.Minute)
	rows := []chat.SessionRow{{ID: "s1", Title: "session", UpdatedAt: updatedAt}}
	groups := toTopGroups(groupSessionsByCWD(rows), i18n.LocaleEN)
	if len(groups) != 1 || len(groups[0].Rows) != 1 {
		t.Fatalf("toTopGroups = %+v", groups)
	}
	if got := groups[0].Rows[0].UpdatedAtLabel; got != "3m ago" {
		t.Errorf("top_dto の UpdatedAtLabel = %q, want 3m ago", got)
	}

	// ツールグループの見出しも en では種別ラベルを翻訳する。
	toolGroup := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindSearch, State: "completed"},
		{Kind: agent.ToolKindRead, State: "completed"},
	}, i18n.LocaleEN)
	if got := toolGroup.Label; got != "Search1 / Read1" {
		t.Errorf("toolGroup.Label = %q, want Search1 / Read1", got)
	}

	// session_menu の相対時刻ラベルも en になる。
	seedMenuRow(t, env.repos, "menu-en", "/a", "menu", updatedAt, nil)
	seedMenuRow(t, env.repos, "viewer", "/a", "viewer", updatedAt, nil)
	e := echo.New()
	e.GET("/sessions/:id/session-menu", NewSessions(env.renderer, markdown.New(), env.service).MenuJSON)
	req := httptest.NewRequest(http.MethodGet, "/sessions/viewer/session-menu", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET session-menu = %d: %s", rec.Code, rec.Body.String())
	}
	var body sessionMenuResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON の復号に失敗しました: %v", err)
	}
	if len(body.Groups) != 1 || len(body.Groups[0].Rows) != 1 {
		t.Fatalf("session-menu = %+v", body)
	}
	if got := body.Groups[0].Rows[0].UpdatedAtLabel; got != "3m ago" {
		t.Errorf("session_menu の UpdatedAtLabel = %q, want 3m ago", got)
	}
}
