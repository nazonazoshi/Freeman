package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"freeman/internal/app"
	"freeman/internal/config"
)

// extractIssuedToken は発行応答の初期データ JSON から平文トークン（64 文字 hex）を取り出す（P1-3b）。
func extractIssuedToken(body string) string {
	m := regexp.MustCompile(`"issued_token":"([0-9a-f]{64})"`).FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

// apiTokenForTest は統合テスト用トークン（32 文字以上）。
const apiTokenForTest = "0123456789abcdef0123456789abcdef"

// newAPITestServer は API トークン付きでテストサーバを構築する。
func newAPITestServer(t *testing.T) *httptest.Server {
	t.Helper()
	cfg := newTestConfig(t)
	cfg.Server.APIToken = apiTokenForTest
	srv := newTestServer(t, cfg)
	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)
	return server
}

// apiGet は Bearer ヘッダ付きで GET する。
func apiGet(t *testing.T, url, token string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s が失敗しました: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("応答の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

// TestAPIUnconfiguredReturns404 はトークン未設定時に全 API が 404 になることを確認する。
func TestAPIUnconfiguredReturns404(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	for _, path := range []string{"/api/v1", "/api/v1/", "/api/v1/openapi.json", "/api/v1/guide.md", "/api/v1/sessions"} {
		status, header, body := apiGet(t, server.URL+path, apiTokenForTest)
		if status != http.StatusNotFound {
			t.Errorf("GET %s のステータス = %d, want 404", path, status)
		}
		if !strings.Contains(body, `"code":"not_found"`) {
			t.Errorf("GET %s の応答に code=not_found がありません: %s", path, body)
		}
		if got := header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s の Cache-Control = %q, want no-store", path, got)
		}
	}
}

// TestAPIDiscovery は正トークンでディスカバリ・OpenAPI・ガイドが返ることを確認する。
func TestAPIDiscovery(t *testing.T) {
	server := newAPITestServer(t)
	base := server.URL

	// 不一致・欠如は 401。APIAuth は APIJSON より先に応答するため no-store も固定する。
	status, header, body := apiGet(t, base+"/api/v1/", "wrong-token-value-0123456789ab")
	if status != http.StatusUnauthorized {
		t.Fatalf("不一致のステータス = %d, want 401", status)
	}
	if got := header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("401 の Cache-Control = %q, want no-store", got)
	}
	if !strings.Contains(body, `"code":"unauthorized"`) {
		t.Errorf("応答に code=unauthorized がありません: %s", body)
	}

	status, _, _ = apiGet(t, base+"/api/v1/", "")
	if status != http.StatusUnauthorized {
		t.Errorf("ヘッダ欠如のステータス = %d, want 401", status)
	}

	// 正トークンでディスカバリ（両パス）。
	for _, path := range []string{"/api/v1", "/api/v1/"} {
		status, _, body := apiGet(t, base+path, apiTokenForTest)
		if status != http.StatusOK {
			t.Fatalf("GET %s のステータス = %d, want 200: %s", path, status, body)
		}
		var discovery struct {
			Name       string            `json:"name"`
			APIVersion string            `json:"api_version"`
			Features   []string          `json:"features"`
			Links      map[string]string `json:"links"`
		}
		if err := json.Unmarshal([]byte(body), &discovery); err != nil {
			t.Fatalf("ディスカバリの解析に失敗しました: %v", err)
		}
		if discovery.Name != "freeman" || discovery.APIVersion != "1" {
			t.Errorf("ディスカバリ = %+v", discovery)
		}
		for _, want := range []string{"discovery", "sessions", "turns", "sse", "idempotency", "followup", "inject"} {
			found := false
			for _, f := range discovery.Features {
				if f == want {
					found = true
				}
			}
			if !found {
				t.Errorf("features に %q がありません: %v", want, discovery.Features)
			}
		}
		if discovery.Links["openapi"] != "/api/v1/openapi.json" || discovery.Links["guide"] != "/api/v1/guide.md" || discovery.Links["sessions"] != "/api/v1/sessions" || discovery.Links["models"] != "/api/v1/models" {
			t.Errorf("links = %v", discovery.Links)
		}
	}

	// OpenAPI とガイド。
	status, _, body = apiGet(t, base+"/api/v1/openapi.json", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("OpenAPI のステータス = %d, want 200", status)
	}
	var spec struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(body), &spec); err != nil {
		t.Fatalf("OpenAPI の解析に失敗しました: %v", err)
	}
	if spec.OpenAPI != "3.1.0" || len(spec.Paths) != 12 {
		t.Errorf("OpenAPI = version %q, paths %d 件", spec.OpenAPI, len(spec.Paths))
	}
	for _, path := range []string{"/api/v1/", "/api/v1/openapi.json", "/api/v1/guide.md"} {
		if _, ok := spec.Paths[path]; !ok {
			t.Errorf("OpenAPI に %s がありません", path)
		}
	}

	status, header, body = apiGet(t, base+"/api/v1/guide.md", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("ガイドのステータス = %d, want 200", status)
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("ガイドの Content-Type = %q", ct)
	}
	for _, want := range []string{"Bearer", "allowed_hosts", "TLS", "GET /api/v1/"} {
		if !strings.Contains(body, want) {
			t.Errorf("ガイドに %q がありません", want)
		}
	}
	if strings.Contains(body, apiTokenForTest) {
		t.Error("ガイドにトークンの実値が含まれています")
	}
}

// TestAPIBasePathDiscovery はベースパス付きでもリンクが正しいことを確認する。
func TestAPIBasePathDiscovery(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.BasePath = "/freeman"
	cfg.Server.APIToken = apiTokenForTest
	srv := newTestServer(t, cfg)
	server := httptest.NewServer(srv.Handler())
	defer server.Close()

	status, _, body := apiGet(t, server.URL+"/freeman/api/v1/", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("ベースパス付きディスカバリのステータス = %d, want 200: %s", status, body)
	}
	var discovery struct {
		Links map[string]string `json:"links"`
	}
	if err := json.Unmarshal([]byte(body), &discovery); err != nil {
		t.Fatalf("ディスカバリの解析に失敗しました: %v", err)
	}
	if discovery.Links["openapi"] != "/freeman/api/v1/openapi.json" || discovery.Links["guide"] != "/freeman/api/v1/guide.md" {
		t.Errorf("ベースパス付き links = %v", discovery.Links)
	}

	// ベースパス無しの /api/v1/ は 404 のまま。
	status, _, _ = apiGet(t, server.URL+"/api/v1/", apiTokenForTest)
	if status != http.StatusNotFound {
		t.Errorf("ベースパス無し /api/v1/ のステータス = %d, want 404", status)
	}
}

// TestAPICSRFExclusionIntegration は実際のアプリ構成で、ベースパス付きでも
// 非 API パスは CSRF で 403 になり、/api/v1foo は API として素通しされず、
// /api/v1/* は Bearer 認証へ到達することを確認する。
func TestAPICSRFExclusionIntegration(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.BasePath = "/freeman"
	cfg.Server.APIToken = apiTokenForTest
	srv := newTestServer(t, cfg)
	server := httptest.NewServer(srv.Handler())
	defer server.Close()

	// 非 API パス（/api/v1foo）は CSRF で 403（Bearer の有無によらず、認証へ到達しない）。
	// 403 は CSRF 検証失敗の文言を含むことを固定し、404/401 と取り違えない。
	post := func(path, token string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, server.URL+path, nil)
		if err != nil {
			t.Fatalf("リクエストの作成に失敗しました: %v", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s が失敗しました: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("応答の読み込みに失敗しました: %v", err)
		}
		return resp.StatusCode, string(body)
	}
	// /api/v1foo 自体は未登録のため 404 になるが、API グループ認証（401）ではなく
	// 通常の 404 であること（/api/v1 の前方一致で素通しされていないこと）を確認する。
	status, body := post("/freeman/api/v1foo", apiTokenForTest)
	if status != http.StatusNotFound {
		t.Errorf("POST /api/v1foo（ベースパス付き）のステータス = %d, want 404", status)
	}
	if !strings.Contains(body, "ページが見つかりません") {
		t.Errorf("POST /api/v1foo の応答が通常の 404 ではありません: %s", body)
	}
	// 実在する非APIのPOSTルートはCSRFで403になること（Bearerがあっても素通ししない）。
	status, body = post("/freeman/options/api/token", apiTokenForTest)
	if status != http.StatusForbidden {
		t.Errorf("POST /options/api/token のステータス = %d, want 403", status)
	}
	if !strings.Contains(body, "CSRF") {
		t.Errorf("非API POST の応答に CSRF 文言がありません: %s", body)
	}
	// 登録外APIパスもグループ認証が効く（未登録でも認証不一致は401、一致は404）。
	status, _ = post("/freeman/api/v1/unknown", "")
	if status != http.StatusUnauthorized {
		t.Errorf("未登録APIパス（認証なし）のステータス = %d, want 401", status)
	}
	status, _ = post("/freeman/api/v1/unknown", apiTokenForTest)
	if status != http.StatusNotFound {
		t.Errorf("未登録APIパス（正トークン）のステータス = %d, want 404", status)
	}
	// GET /api/v1/openapi.json は正トークンで通過し、未登録ではない。
	status, _, _ = apiGet(t, server.URL+"/freeman/api/v1/openapi.json", apiTokenForTest)
	if status != http.StatusOK {
		t.Errorf("OpenAPI のステータス = %d, want 200", status)
	}
}

// TestOpenAPIContract は OpenAPI paths と登録ルートを双方向に突き合わせる契約テスト。
// M1 時点で登録済みの API ルートのみを対象とし、/api/v1 と /api/v1/ は別名として扱う。
func TestOpenAPIContract(t *testing.T) {
	for _, tt := range []struct {
		name     string
		basePath string
	}{
		{name: "ベースパス無し"},
		{name: "ベースパス付き", basePath: "/freeman"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.Server.BasePath = tt.basePath
			cfg.Server.APIToken = apiTokenForTest
			srv := newTestServer(t, cfg)
			server := httptest.NewServer(srv.Handler())
			defer server.Close()

			status, _, body := apiGet(t, server.URL+tt.basePath+"/api/v1/openapi.json", apiTokenForTest)
			if status != http.StatusOK {
				t.Fatalf("OpenAPI 取得のステータス = %d, want 200", status)
			}
			var spec struct {
				Servers []struct {
					URL string `json:"url"`
				} `json:"servers"`
				Paths map[string]struct {
					Get map[string]any `json:"get"`
				} `json:"paths"`
			}
			if err := json.Unmarshal([]byte(body), &spec); err != nil {
				t.Fatalf("OpenAPI の解析に失敗しました: %v", err)
			}
			// servers と paths が二重プレフィックスにならないこと（/api/v1 が servers に無い）。
			for _, s := range spec.Servers {
				if strings.Contains(s.URL, "/api/v1") {
					t.Errorf("servers.url %q が paths と二重プレフィックスになっています", s.URL)
				}
			}
			// OpenAPI paths（ベースパスを剥がす）を正規化する。
			// /api/v1 と /api/v1/ は別名なので 1 系統に寄せる。
			openAPIPaths := map[string]bool{}
			for p := range spec.Paths {
				trimmed := strings.TrimPrefix(p, tt.basePath)
				if trimmed == "/api/v1" {
					trimmed = "/api/v1/"
				}
				openAPIPaths[trimmed] = true
			}
			// 登録ルート（全メソッド）。Echo の :param 表記を OpenAPI の {param} 表記へ寄せる。
			// グループの自動 404 ルートは除外する。
			registered := map[string]bool{}
			for _, r := range srv.Routes() {
				if !strings.HasPrefix(r.Path, tt.basePath+"/api/v1") && r.Path != tt.basePath+"/api/v1" {
					continue
				}
				trimmed := strings.TrimPrefix(r.Path, tt.basePath)
				if trimmed == "/api/v1" {
					trimmed = "/api/v1/"
				}
				// Echo グループの catch-all（/*）は契約対象外。
				if strings.HasSuffix(trimmed, "/*") || trimmed == "/api/v1/*" {
					continue
				}
				// Echo の :id を {id} へ変換する（OpenAPI 表記に合わせる）。
				trimmed = strings.ReplaceAll(trimmed, ":id", "{id}")
				registered[trimmed] = true
			}
			for p := range openAPIPaths {
				if !registered[p] {
					t.Errorf("OpenAPI にある %s が登録されていません", p)
				}
			}
			for p := range registered {
				if !openAPIPaths[p] {
					t.Errorf("登録済み %s が OpenAPI にありません", p)
				}
			}
			// M2 時点の想定集合を明示で固定する（M3 以降のパスの混入を検出する）。
			want := map[string]bool{
				"/api/v1/": true, "/api/v1/openapi.json": true, "/api/v1/guide.md": true,
				"/api/v1/models":                    true,
				"/api/v1/sessions":                  true,
				"/api/v1/sessions/{id}":             true,
				"/api/v1/sessions/{id}/messages":    true,
				"/api/v1/sessions/{id}/attachments": true,
				"/api/v1/turns/{id}":                true,
				"/api/v1/turns/{id}/events":         true,
				"/api/v1/turns/{id}/cancel":         true,
				"/api/v1/maintenance":               true,
			}
			if len(registered) != len(want) {
				t.Errorf("登録APIルート = %v, want %v", registered, want)
			}
			for p := range want {
				if !registered[p] {
					t.Errorf("登録APIルートに %s がありません: %v", p, registered)
				}
			}
		})
	}
}

// TestAPITokenNotInLogs はトークンがログ・エラー・ガイド・OpenAPI に出ないことを確認する。
// （計画 §8.1 の秘密情報テスト。MCP 秘密情報テストと同型でログ出力先を差し替える。）
func TestAPITokenNotInLogs(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	cfg := newTestConfig(t)
	cfg.Server.APIToken = apiTokenForTest
	opts := newTestOptions(t, cfg, logger)
	srv, err := app.New(cfg, logger, opts)
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	server := httptest.NewServer(srv.Handler())
	defer server.Close()

	// 短トークン検証エラーに平文が出ないこと（起動時解決）。
	shortTok := "short-secret-token-value"
	badCfg := newTestConfig(t)
	badCfg.Server.APIToken = shortTok
	t.Setenv(config.EnvAPIToken, "")
	if _, err := badCfg.ResolveAPIToken(); err == nil {
		t.Fatal("短いトークンでエラーになっていません")
	} else if strings.Contains(err.Error(), shortTok) {
		t.Errorf("短トークンエラーに平文が出ています: %s", err)
	}
	// エラー応答・ガイド・OpenAPI・ディスカバリに平文が出ないこと（発行前）。
	for _, path := range []string{"/api/v1/", "/api/v1/openapi.json", "/api/v1/guide.md"} {
		status, _, body := apiGet(t, server.URL+path, apiTokenForTest)
		if status != http.StatusOK {
			t.Fatalf("GET %s のステータス = %d, want 200", path, status)
		}
		if strings.Contains(body, apiTokenForTest) {
			t.Errorf("%s にトークンの実値が含まれています", path)
		}
	}
	// 発行済みの間は直接 POST しても再発行できず（409）、旧トークンが失効しないこと。
	b := newBrowser(t, server, "")
	b.load()
	resp, _ := b.postJSON("/options/api/issue", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("発行済みでの再発行のステータス = %d, want 409", resp.StatusCode)
	}
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", apiTokenForTest); s != http.StatusOK {
		t.Fatalf("再発行拒否後の旧トークンのステータス = %d, want 200", s)
	}
	// 先に無効化してから発行する（発行は即時に反映される）。
	resp, _ = b.postJSON("/options/api/token", map[string]string{"action": "clear"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("無効化のステータス = %d, want 200", resp.StatusCode)
	}
	resp, issueBody := b.postJSON("/options/api/issue", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("発行のステータス = %d, want 200: %s", resp.StatusCode, issueBody)
	}
	// 発行応答に平文が 1 度だけ出るのは仕様。一方ログには出さない。
	if issued := extractIssuedToken(string(issueBody)); issued != "" {
		if strings.Contains(logBuf.String(), issued) {
			t.Error("ログに発行トークンが含まれています")
		}
	}
	// 発行は即時反映される：旧トークンは 401、新トークンは 200 で、どちらも応答に平文は出ない。
	issued := extractIssuedToken(string(issueBody))
	if issued == "" {
		t.Fatal("発行応答に平文がありません")
	}
	for _, path := range []string{"/api/v1/", "/api/v1/openapi.json", "/api/v1/guide.md"} {
		status, _, body := apiGet(t, server.URL+path, apiTokenForTest)
		if status != http.StatusUnauthorized {
			t.Errorf("GET %s（旧トークン）のステータス = %d, want 401", path, status)
		}
		if strings.Contains(body, apiTokenForTest) || strings.Contains(body, issued) {
			t.Errorf("%s にトークンの実値が含まれています", path)
		}
		status, _, body = apiGet(t, server.URL+path, issued)
		if status != http.StatusOK {
			t.Fatalf("GET %s（発行済み）のステータス = %d, want 200", path, status)
		}
		if strings.Contains(body, issued) {
			t.Errorf("%s に発行トークンの実値が含まれています", path)
		}
	}
	_, _, errBody := apiGet(t, server.URL+"/api/v1/", "wrong-"+apiTokenForTest)
	if strings.Contains(errBody, apiTokenForTest) || strings.Contains(errBody, "wrong-"+apiTokenForTest) || strings.Contains(errBody, issued) {
		t.Errorf("401 応答にトークンが含まれています: %s", errBody)
	}
	if strings.Contains(logBuf.String(), apiTokenForTest) {
		t.Error("ログにトークンが含まれています")
	}
}
