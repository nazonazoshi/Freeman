package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
)

// newEcho はテスト用の Echo を返す。
func newEcho() *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = func(c *echo.Context, err error) {
		_ = c.NoContent(echo.StatusCode(err))
	}
	return e
}

// do はリクエストを実行してレスポンスを返す。
func do(e *echo.Echo, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestAllowedHosts(t *testing.T) {
	e := newEcho()
	e.Pre(AllowedHosts([]string{"localhost", "127.0.0.1"}))
	e.GET("/", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	tests := []struct {
		name       string
		host       string
		wantStatus int
	}{
		{name: "localhost", host: "localhost:8787", wantStatus: http.StatusOK},
		{name: "127.0.0.1", host: "127.0.0.1:8787", wantStatus: http.StatusOK},
		{name: "大文字小文字を区別しない", host: "LOCALHOST:8787", wantStatus: http.StatusOK},
		{name: "ポートなし", host: "127.0.0.1", wantStatus: http.StatusOK},
		{name: "外部ホスト", host: "evil.example", wantStatus: http.StatusBadRequest},
		{name: "IPv6 ループバックは未許可", host: "[::1]:8787", wantStatus: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
			req.Host = tt.host
			rec := do(e, req)
			if rec.Code != tt.wantStatus {
				t.Errorf("Host %q のステータス = %d, want %d", tt.host, rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestAllowedHostsEmptyAllowsAll(t *testing.T) {
	e := newEcho()
	e.Pre(AllowedHosts(nil))
	e.GET("/", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	req := httptest.NewRequest(http.MethodGet, "http://evil.example/", nil)
	if rec := do(e, req); rec.Code != http.StatusOK {
		t.Errorf("Host 制限なしのステータス = %d, want 200", rec.Code)
	}
}

func TestCSRF(t *testing.T) {
	e := newEcho()
	e.Use(CSRF(CSRFConfig{}))
	e.GET("/", func(c *echo.Context) error {
		return c.String(http.StatusOK, Token(c))
	})
	e.POST("/submit", func(c *echo.Context) error {
		return c.String(http.StatusOK, Token(c))
	})

	// GET でトークンが発行され、クッキーとリクエストスコープの値が一致する。
	first := do(e, httptest.NewRequest(http.MethodGet, "http://localhost/", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", first.Code)
	}
	cookies := first.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("クッキー数 = %d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != defaultCSRFCookieName {
		t.Errorf("クッキー名 = %q, want %q", cookie.Name, defaultCSRFCookieName)
	}
	if cookie.Value == "" {
		t.Fatal("CSRF トークンが空です")
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q, want /", cookie.Path)
	}
	if token := first.Body.String(); token != cookie.Value {
		t.Errorf("ハンドラのトークン = %q, want クッキー値 %q", token, cookie.Value)
	}

	postWithHeader := func(token string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/submit", nil)
		req.AddCookie(cookie)
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		return req
	}

	t.Run("ヘッダのトークンで通過", func(t *testing.T) {
		rec := do(e, postWithHeader(cookie.Value))
		if rec.Code != http.StatusOK {
			t.Errorf("ステータス = %d, want 200", rec.Code)
		}
		if rec.Body.String() != cookie.Value {
			t.Errorf("検証後のトークン = %q, want %q", rec.Body.String(), cookie.Value)
		}
	})

	t.Run("トークンなしは拒否", func(t *testing.T) {
		rec := do(e, postWithHeader(""))
		if rec.Code != http.StatusForbidden {
			t.Errorf("ステータス = %d, want 403", rec.Code)
		}
	})

	t.Run("クッキーなしは拒否", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/submit", nil)
		req.Header.Set("X-CSRF-Token", cookie.Value)
		if rec := do(e, req); rec.Code != http.StatusForbidden {
			t.Errorf("ステータス = %d, want 403", rec.Code)
		}
	})

	t.Run("不一致は拒否", func(t *testing.T) {
		if rec := do(e, postWithHeader("deadbeef")); rec.Code != http.StatusForbidden {
			t.Errorf("ステータス = %d, want 403", rec.Code)
		}
	})

	t.Run("クエリ文字列のトークンは受け付けない", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost,
			"http://localhost/submit?_csrf_token="+url.QueryEscape(cookie.Value), nil)
		req.AddCookie(cookie)
		if rec := do(e, req); rec.Code != http.StatusForbidden {
			t.Errorf("ステータス = %d, want 403", rec.Code)
		}
	})

	t.Run("フォームのトークンで通過", func(t *testing.T) {
		form := url.Values{"_csrf_token": {cookie.Value}}.Encode()
		req := httptest.NewRequest(http.MethodPost, "http://localhost/submit", strings.NewReader(form))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationForm)
		req.AddCookie(cookie)
		if rec := do(e, req); rec.Code != http.StatusOK {
			t.Errorf("ステータス = %d, want 200", rec.Code)
		}
	})
}

func TestCSRFSkipsUnroutedRequests(t *testing.T) {
	e := newEcho()
	e.Use(CSRF(CSRFConfig{}))
	e.POST("/submit", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })

	rec := do(e, httptest.NewRequest(http.MethodPost, "http://localhost/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("ステータス = %d, want 404（CSRF は未ルーティングを 403 にしない）", rec.Code)
	}
}

func TestRequestID(t *testing.T) {
	e := newEcho()
	e.Pre(RequestID())
	var seen string
	e.GET("/", func(c *echo.Context) error {
		seen = RequestIDFrom(c)
		return c.NoContent(http.StatusOK)
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "http://localhost/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", rec.Code)
	}
	id := rec.Header().Get(echo.HeaderXRequestID)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Errorf("X-Request-Id = %q, want 32 桁の hex", id)
	}
	if seen != id {
		t.Errorf("Context のリクエスト ID = %q, want ヘッダ値 %q", seen, id)
	}
}

func TestNormalizeRedirectsUppercasePath(t *testing.T) {
	e := newEcho()
	e.Pre(Normalize(""))
	e.GET("/items", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	rec := do(e, httptest.NewRequest(http.MethodGet, "http://localhost/Items?q=1", nil))
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("ステータス = %d, want 301", rec.Code)
	}
	if location := rec.Header().Get(echo.HeaderLocation); location != "/items?q=1" {
		t.Errorf("Location = %q, want /items?q=1", location)
	}
}

// TestNormalizeSkipsAssets は大文字を含む静的アセットのパスをリダイレクトしないことを確認する。
func TestNormalizeSkipsAssets(t *testing.T) {
	tests := []struct {
		name     string
		basePath string
		path     string
	}{
		{name: "ベースパス無し", path: "/assets/Dialog.js"},
		{name: "ベースパス無し assets 直下", path: "/assets"},
		{name: "ベースパス付き", basePath: "/sub", path: "/sub/assets/Panel.js"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEcho()
			e.Pre(Normalize(tt.basePath))
			e.GET(tt.path, func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

			rec := do(e, httptest.NewRequest(http.MethodGet, "http://localhost"+tt.path, nil))
			if rec.Code != http.StatusOK {
				t.Errorf("ステータス = %d, want 200（Location=%q）", rec.Code, rec.Header().Get(echo.HeaderLocation))
			}
		})
	}
}

func TestAccessLogOmitsQueryString(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	e := newEcho()
	e.Pre(AccessLog(logger))
	e.GET("/items", func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) })
	e.GET("/missing", func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusNotFound, "見つかりません")
	})

	req := httptest.NewRequest(http.MethodGet, "http://localhost/items?api_key=secret-value", nil)
	if rec := do(e, req); rec.Code != http.StatusNoContent {
		t.Fatalf("ステータス = %d, want 204", rec.Code)
	}
	if rec := do(e, httptest.NewRequest(http.MethodGet, "http://localhost/missing", nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("ステータス = %d, want 404", rec.Code)
	}

	logged := buf.String()
	if !strings.Contains(logged, "path=/items") {
		t.Errorf("アクセスログにパスがありません: %s", logged)
	}
	if !strings.Contains(logged, "status=204") {
		t.Errorf("アクセスログに 204 がありません: %s", logged)
	}
	if !strings.Contains(logged, "status=404") {
		t.Errorf("アクセスログに 404 がありません: %s", logged)
	}
	if strings.Contains(logged, "secret-value") {
		t.Errorf("アクセスログにクエリ文字列が含まれています: %s", logged)
	}
}

// TestAPIAuth は Bearer 認証の未設定 404・不一致 401・一致通過を確認する。
func TestAPIAuth(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	okHandler := func(c *echo.Context) error { return c.String(http.StatusOK, "ok") }

	newServer := func(want string) *echo.Echo {
		e := newEcho()
		e.GET("/api/v1/", okHandler, APIAuth(func() string { return want }))
		return e
	}
	bearer := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		return req
	}

	t.Run("未設定は 404 と code=not_found", func(t *testing.T) {
		rec := do(newServer(""), bearer())
		if rec.Code != http.StatusNotFound {
			t.Fatalf("ステータス = %d, want 404", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"code":"not_found"`) {
			t.Errorf("応答に code=not_found がありません: %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), token) {
			t.Errorf("応答にトークンが漏れています: %s", rec.Body.String())
		}
	})

	t.Run("一致は通過", func(t *testing.T) {
		rec := do(newServer(token), bearer())
		if rec.Code != http.StatusOK {
			t.Errorf("ステータス = %d, want 200", rec.Code)
		}
	})

	t.Run("不一致は 401 と WWW-Authenticate", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/", nil)
		req.Header.Set("Authorization", "Bearer wrong-token-value-123456789012")
		rec := do(newServer(token), req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("ステータス = %d, want 401", rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("WWW-Authenticate = %q, want Bearer", got)
		}
		if !strings.Contains(rec.Body.String(), `"code":"unauthorized"`) {
			t.Errorf("応答に code=unauthorized がありません: %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "wrong-token") || strings.Contains(rec.Body.String(), token) {
			t.Errorf("応答にトークンが漏れています: %s", rec.Body.String())
		}
	})

	t.Run("ヘッダ欠如は 401", func(t *testing.T) {
		rec := do(newServer(token), httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("ステータス = %d, want 401", rec.Code)
		}
	})
}

// TestCSRFAPIExclusion は /api/v1 のパス境界で CSRF を除外すること（/api/v1foo は除外しない）を確認する。
func TestCSRFAPIExclusion(t *testing.T) {
	tests := []struct {
		name         string
		basePath     string
		path         string
		wantExcluded bool
	}{
		{name: "ベースパス無し完全一致", path: "/api/v1", wantExcluded: true},
		{name: "ベースパス無し配下", path: "/api/v1/", wantExcluded: true},
		{name: "ベースパス無し配下パス", path: "/api/v1/openapi.json", wantExcluded: true},
		{name: "ベースパス無し境界外は除外しない", path: "/api/v1foo"},
		{name: "ベースパス付き完全一致", basePath: "/sub", path: "/sub/api/v1", wantExcluded: true},
		{name: "ベースパス付き配下", basePath: "/sub", path: "/sub/api/v1/guide.md", wantExcluded: true},
		{name: "ベースパス付き境界外は除外しない", basePath: "/sub", path: "/sub/api/v1foo"},
		{name: "別ベースパスは除外しない", basePath: "/sub", path: "/api/v1/"},
		{name: "通常パスは除外しない", path: "/sessions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEcho()
			e.Use(CSRF(CSRFConfig{BasePath: tt.basePath}))
			e.POST(tt.path, func(c *echo.Context) error { return c.NoContent(http.StatusOK) })

			req := httptest.NewRequest(http.MethodPost, "http://localhost"+tt.path, nil)
			rec := do(e, req)
			// 期待値はテスト表に明示する（実装の isAPIPath から期待ステータスを導かない）。
			wantStatus := http.StatusForbidden
			if tt.wantExcluded {
				wantStatus = http.StatusOK
			}
			if rec.Code != wantStatus {
				t.Errorf("POST %s のステータス = %d, want %d（wantExcluded=%v）", tt.path, rec.Code, wantStatus, tt.wantExcluded)
			}
		})
	}
}
