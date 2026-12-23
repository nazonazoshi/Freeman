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

// seedMenuRow はメニュー用テストのセッションを 1 行入れる。
func seedMenuRow(t *testing.T, repos *repository.Repos, id, cwd, title string,
	updatedAt time.Time, mutate func(*repository.Session)) {
	t.Helper()
	row := repository.Session{
		ID: id, CWD: cwd, Provider: "opencode-go", Model: "m1",
		Kind: repository.KindRoot, CreatedAt: updatedAt, UpdatedAt: updatedAt,
	}
	if title != "" {
		row.Title = &title
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := repos.Sessions.Create(t.Context(), row); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
}

// TestSortCWDGroupsByLatestSession はヘッダーのセッションメニューでフォルダが
// 名前順ではなく最新セッションの更新日時が新しい順に並ぶことを固定する。
func TestSortCWDGroupsByLatestSession(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []chat.SessionRow{
		// 入力はフォルダ名順だが、/gamma に最新セッションがある。
		{ID: "alpha-old", CWD: "/alpha", UpdatedAt: base.Add(1 * time.Hour)},
		{ID: "alpha-new", CWD: "/alpha", UpdatedAt: base.Add(2 * time.Hour)},
		{ID: "beta", CWD: "/beta", UpdatedAt: base.Add(1 * time.Hour)},
		{ID: "gamma", CWD: "/gamma", UpdatedAt: base.Add(3 * time.Hour)},
	}
	groups := groupSessionsByCWD(rows)
	sortCWDGroupsByLatestSession(groups)
	want := []string{"/gamma", "/alpha", "/beta"}
	if len(groups) != len(want) {
		t.Fatalf("グループ数 = %d, want %d", len(groups), len(want))
	}
	for i, path := range want {
		if groups[i].Path != path {
			t.Fatalf("フォルダ[%d] = %q, want %q（最新セッションの新しい順）", i, groups[i].Path, path)
		}
	}
	if groups[1].Rows[0].ID != "alpha-new" || groups[1].Rows[1].ID != "alpha-old" {
		t.Errorf("/alpha の行順 = %q, %q, want alpha-new, alpha-old",
			groups[1].Rows[0].ID, groups[1].Rows[1].ID)
	}
}

// TestSessionMenuJSON は GET /session-menu が cwd ごとに最新 10 件までを返し、
// ゴミ箱・一時・子セッションを含めないことを固定する。
func TestSessionMenuJSON(t *testing.T) {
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

	base := time.Now().UTC().Truncate(time.Millisecond)
	for i := 1; i <= 12; i++ {
		id := "a" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		title := "セッション" + id
		seedMenuRow(t, repos, id, "/a", title, base.Add(time.Duration(i)*time.Minute), nil)
	}
	newer := base.Add(time.Hour)
	seedMenuRow(t, repos, "trashed", "/a", "ゴミ箱", newer, nil)
	if err := repos.Sessions.Trash(t.Context(), "trashed", newer); err != nil {
		t.Fatalf("ゴミ箱移動に失敗しました: %v", err)
	}
	seedMenuRow(t, repos, "ephemeral", "/a", "一時", newer, func(row *repository.Session) {
		row.Ephemeral = true
	})
	parent := "a12"
	seedMenuRow(t, repos, "child", "/a", "子", newer, func(row *repository.Session) {
		row.Kind = repository.KindSubagent
		row.ParentID = &parent
	})
	seedMenuRow(t, repos, "b1", "/b", "", newer, nil) // タイトル未設定は (無題)

	e := echo.New()
	e.GET("/sessions/:id/session-menu", NewSessions(renderer, markdown.New(), service).MenuJSON)
	req := httptest.NewRequest(http.MethodGet, "/sessions/a12/session-menu", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body sessionMenuResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("JSON の復号に失敗しました: %v (body=%s)", err, rec.Body.String())
	}
	byPath := map[string]sessionMenuGroupDTO{}
	for _, group := range body.Groups {
		byPath[group.Path] = group
	}
	if len(body.Groups) != 2 || body.Groups[0].Path != "/b" || body.Groups[1].Path != "/a" {
		t.Errorf("グループ順 = %+v, want /b が最新なので先頭", body.Groups)
	}
	rowsA := byPath["/a"].Rows
	if byPath["/a"].Label != "a" {
		t.Errorf("/a のラベル = %q, want フォルダ名 a", byPath["/a"].Label)
	}
	if len(rowsA) != 10 {
		t.Fatalf("/a の行数 = %d, want 10（現在のセッションを除いても 10 件）: %+v", len(rowsA), rowsA)
	}
	if rowsA[0].ID != "a11" || rowsA[0].Title != "セッションa11" || rowsA[0].UpdatedAtLabel == "" {
		t.Errorf("/a の先頭 = %+v, want a11 と相対時刻", rowsA[0])
	}
	for _, row := range rowsA {
		if row.ID == "a12" || row.ID == "trashed" || row.ID == "ephemeral" || row.ID == "child" {
			t.Errorf("除外対象が含まれています: %+v", row)
		}
	}
	rowsB := byPath["/b"].Rows
	if len(rowsB) != 1 || rowsB[0].Title != "(無題)" {
		t.Errorf("/b = %+v, want 1 件でタイトル (無題)", rowsB)
	}

	// session_menu.max_per_cwd を変えると即時に件数へ反映される。
	cfg.SessionMenu.MaxPerCWD = 2
	req = httptest.NewRequest(http.MethodGet, "/sessions/a12/session-menu", nil)
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("設定変更後の状態コード = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	body = sessionMenuResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("設定変更後の JSON の復号に失敗しました: %v (body=%s)", err, rec.Body.String())
	}
	for _, group := range body.Groups {
		if group.Path == "/a" && len(group.Rows) != 2 {
			t.Errorf("設定変更後の /a の行数 = %d, want 2", len(group.Rows))
		}
	}
}
