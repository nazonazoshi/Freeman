package app_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/app"
	"freeman/internal/config"
	"freeman/internal/mcp"
	"freeman/internal/mcp/mcptest"
	"freeman/internal/provider"
	"freeman/internal/run"
	"freeman/internal/web/chat"
)

// newMCPTestServer は MCP の Manager を配線したサーバを返す。
func newMCPTestServer(t *testing.T, cfg *config.Config) *httptest.Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := mcp.New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	server := httptest.NewServer(newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.MCP = manager
	}).Handler())
	t.Cleanup(server.Close)
	return server
}

// TestOptionsMCPFragment は MCP サーバ設定画面が shell と初期データを出すことを固定する（A49）。
// 画面本体（更新ボタン等）は Svelte アイランド（McpOptions.svelte）が描く。
func TestOptionsMCPFragment(t *testing.T) {
	cfg := newTestConfig(t)
	server := newMCPTestServer(t, cfg)
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET /options/mcp のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		"Freeman - MCP サーバの設定",
		`id="options-mcp-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-mcp.js",
		`"mcp":{`,
		`"servers":[]`,
		`"counts":{"published":0,"cached":0,"dropped":0}`,
		`"csrf_token":`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("MCP 画面の shell に %q がありません", want)
		}
	}
	// 画面本体は Svelte 側が描くため、旧ボタン属性や options.js は shell に残っていないこと。
	if strings.Contains(page, "data-mcp-refresh-form") {
		t.Error("shell に旧更新ボタンの属性が残っています（Svelte へ移したはず）")
	}
	if strings.Contains(page, "assets/options.js") {
		t.Error("shell に options.js が残っています（Svelte へ移したはず）")
	}
}

// TestOptionsMCPRefreshWithoutServers はサーバ 0 件でも更新を受け付け、
// 未設定の案内を出すことを固定する（§12.3.2）。
func TestOptionsMCPRefreshWithoutServers(t *testing.T) {
	cfg := newTestConfig(t)
	server := newMCPTestServer(t, cfg)
	b := newBrowser(t, server, "")
	b.load()

	resp, respBody := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{`"servers":[]`, `"notice":"MCP サーバへ接続し、ツール一覧を更新しました。次に開始するターンから使えます。"`} {
		if !strings.Contains(string(respBody), want) {
			t.Errorf("更新応答 JSON に %q がありません: %s", want, respBody)
		}
	}
	status, page := b.get("/options/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET /options/mcp のステータス = %d, want 200", status)
	}
	for _, want := range []string{`id="options-mcp-root"`, `"servers":[]`} {
		if !strings.Contains(page, want) {
			t.Errorf("未設定の案内（DTO）に %q がありません: %s", want, page)
		}
	}
}

// TestOptionsMCPRefreshWithoutManager は MCP 未配線時の応答を固定する。
func TestOptionsMCPRefreshWithoutManager(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	resp, _ := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("ステータス = %d, want 422", resp.StatusCode)
	}
}

// withTestProvider は config.json の JSON に、テスト用の最小プロファイルを足す。
// 既存ファイルには既定プロファイルや各項目の既定値が補われないため。
func withTestProvider(body []byte) ([]byte, error) {
	doc := map[string]any{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, err
		}
	}
	providers, _ := doc["providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}
	for name, raw := range providers {
		profile, _ := raw.(map[string]any)
		if profile == nil {
			profile = map[string]any{}
		}
		for key, value := range map[string]any{"protocol": "openai-chat", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 300} {
			if _, ok := profile[key]; !ok {
				profile[key] = value
			}
		}
		providers[name] = profile
	}
	if _, ok := providers["opencode-go"]; !ok {
		providers["opencode-go"] = map[string]any{
			"protocol":        "openai-chat",
			"base_url":        "https://example.test/v1",
			"user_agent":      "freeman/0.1",
			"timeout_seconds": 300,
		}
	}
	doc["providers"] = providers
	if _, ok := doc["default_provider"]; !ok {
		doc["default_provider"] = "opencode-go"
	}
	return json.Marshal(doc)
}

// newMCPTestConfig は MCP サーバを設定した config.json を書いて読み込む。
func newMCPTestConfig(t *testing.T, body string) *config.Config {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("FREEMAN_HOME の作成に失敗しました: %v", err)
	}
	data, err := withTestProvider([]byte(body))
	if err != nil {
		t.Fatalf("テスト設定の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, config.ConfigFileName), data, 0o600); err != nil {
		t.Fatalf("config.json の書き込みに失敗しました: %v", err)
	}
	cfg, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	return cfg
}

// newMCPConfiguredServer は MCP サーバを設定した設定を用意し、キャッシュを置いたうえで
// サーバを組み立てる。cacheTools は「サーバ名 → キャッシュに書くツール名」。
func newMCPConfiguredServer(t *testing.T, body string, cacheTools map[string][]string) (*httptest.Server, *config.Config) {
	t.Helper()
	cfg := newMCPTestConfig(t, body)
	if len(cacheTools) > 0 {
		servers := make(map[string]mcptest.CacheServer, len(cacheTools))
		for name, tools := range cacheTools {
			servers[name] = mcptest.CacheServer{
				ConfigSHA256: cfg.MCP.Servers[name].ConfigSHA256(),
				Tools:        tools,
			}
		}
		mcptest.WriteCache(t, cfg.MCP.CacheFile, servers)
	}
	return newMCPTestServer(t, cfg), cfg
}

// TestOptionsMCPListShowsStateWithoutSecrets は MCP 節の一覧と A45 を固定する（§12.14）。
func TestOptionsMCPListShowsStateWithoutSecrets(t *testing.T) {
	body := `{
	  "mcp": {"servers": {
	    "docs": {
	      "transport": "http",
	      "url": "https://example.com/mcp",
	      "headers": {"Authorization": "Bearer SUPERSECRET"},
	      "env": {"DOCS_TOKEN": "SUPERSECRET"}
	    },
	    "local": {
	      "transport": "stdio",
	      "command": "/usr/bin/node",
	      "args": ["--token", "SUPERSECRET"],
	      "env": {"NODE_TOKEN": "SUPERSECRET"},
	      "enabled": false
	    }
	  }}
	}`
	server, _ := newMCPConfiguredServer(t, body, map[string][]string{"docs": {"search_code"}})
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET /options/mcp のステータス = %d, want 200", status)
	}
	// P1-5a: 画面本体は Svelte が描くため、状態は初期データ JSON で固定する
	// （表示文言そのものは McpOptions.test.ts が固定する）。
	for _, want := range []string{
		`"name":"docs"`, `"target":"https://example.com/mcp"`, `"state_label":"使用可能"`, `"enabled":true`,
		`"name":"local"`, `"target":"/usr/bin/node"`, `"enabled":false`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("MCP 節の初期データに %q がありません", want)
		}
	}
	// env / headers / args の値は出さない（R-MCP-8 / A45）。
	for _, secret := range []string{"SUPERSECRET", "Bearer", "DOCS_TOKEN", "NODE_TOKEN", "Authorization", "--token"} {
		if strings.Contains(page, secret) {
			t.Errorf("HTML に %q が出ています", secret)
		}
	}
}

// TestOptionsMCPEnabledToggle は enabled の保存と config.json への反映を固定する（§12.14）。
func TestOptionsMCPEnabledToggle(t *testing.T) {
	body := `{
	  "providers": {"openrouter": {"api_key": "sk-live-secret"}},
	  "mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}
	}`
	server, cfg := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	resp, respBody := b.postJSON("/options/mcp/docs/enabled", map[string]bool{"enabled": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{"MCP サーバを無効にしました", `"pending_restart":true`} {
		if !strings.Contains(string(respBody), want) {
			t.Errorf("無効化応答 JSON に %q がありません: %s", want, respBody)
		}
	}

	// enabled/APIキーは config テーブルが正。config.json には平文も暗号文も書かない。
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("config.json の読み込みに失敗しました: %v", err)
	}
	// 初回シード前のファイルには平文のまま残る（移行は自動シード済みで、ファイルは書き換えない）。
	// ここでは DB 側が正であることだけを見る。
	if strings.Contains(string(data), "enc:v1:") {
		t.Error("config.json に暗号文が残っています（DB が正）")
	}
	reloaded := reloadConfigWithDB(t, cfg)
	if reloaded.Providers["openrouter"].APIKey != "sk-live-secret" {
		t.Error("API キーが復号できません（二重暗号化の疑い）")
	}
	if reloaded.MCP.Servers["docs"].IsEnabled() {
		t.Error("DB の enabled が false になっていません")
	}

	// 有効へ戻す。
	resp, respBody = b.postJSON("/options/mcp/docs/enabled", map[string]bool{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "MCP サーバを有効にしました") {
		t.Errorf("有効化応答 JSON に notice がありません: %s", respBody)
	}
	reloaded = reloadConfigWithDB(t, cfg)
	if !reloaded.MCP.Servers["docs"].IsEnabled() {
		t.Error("config.json の enabled が true になっていません")
	}
	if reloaded.Providers["openrouter"].APIKey != "sk-live-secret" {
		t.Error("有効化の保存で API キーが壊れました")
	}
}

// TestOptionsMCPEnabledUnknownServer は存在しないサーバが 404 になることを固定する（§12.14）。
func TestOptionsMCPEnabledUnknownServer(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	server, _ := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	resp, _ := b.postJSON("/options/mcp/missing/enabled", map[string]bool{"enabled": true})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ステータス = %d, want 404", resp.StatusCode)
	}
}

// TestOptionsMCPRefreshShowsResults は更新結果の整形表示を固定する（§12.14）。
//
// 到達できるサーバを 1 台、接続できないサーバを 1 台用意する。
func TestOptionsMCPRefreshShowsResults(t *testing.T) {
	mcpServer := mcptest.NewServer(t, nil)
	body := `{"mcp": {"servers": {
	  "docs": {"transport": "http", "url": "` + mcpServer.URL + `"},
	  "broken": {"transport": "http", "url": "http://127.0.0.1:1/mcp"}
	}}}`
	server, _ := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	resp, respBody := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{
		"接続できなかったサーバは一覧の理由を確認してください",
		`"at_label":`,
		"docs: 成功（1 件）",
		"broken: 失敗（",
	} {
		if !strings.Contains(string(respBody), want) {
			t.Errorf("更新結果に %q がありません: %s", want, respBody)
		}
	}
}

// TestOptionsMCPRefreshSucceeds は全サーバ成功時の notice を固定する（§12.14）。
func TestOptionsMCPRefreshSucceeds(t *testing.T) {
	mcpServer := mcptest.NewServer(t, nil)
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "` + mcpServer.URL + `"}}}}`
	server, _ := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	resp, respBody := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "docs: 成功（1 件）") || !strings.Contains(string(respBody), "ツール一覧を更新しました") {
		t.Errorf("更新結果に成功の行がありません: %s", respBody)
	}
}

// TestOptionsMCPEnabledKeepsHandEdits は起動中の手編集を enabled の保存で失わないことを固定する（§12.14）。
func TestOptionsMCPEnabledKeepsHandEdits(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	server, cfg := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	// 起動後に config.json を手編集してサーバを追加する。
	edited := `{"mcp": {"servers": {
	  "docs": {"transport": "http", "url": "https://example.com/mcp"},
	  "added": {"transport": "stdio", "command": "npx"}
	}}}`
	editedWithProvider, err := withTestProvider([]byte(edited))
	if err != nil {
		t.Fatalf("テスト設定の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(cfg.ConfigPath, editedWithProvider, 0o600); err != nil {
		t.Fatalf("config.json の書き換えに失敗しました: %v", err)
	}

	resp, _ := b.postJSON("/options/mcp/docs/enabled", map[string]bool{"enabled": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", resp.StatusCode)
	}

	reloaded := reloadConfigWithDB(t, cfg)
	if _, ok := reloaded.MCP.Servers["added"]; !ok {
		t.Error("起動中に手編集したサーバが失われました")
	}
	if reloaded.MCP.Servers["docs"].IsEnabled() {
		t.Error("DB の docs の enabled が false になっていません")
	}
	if !reloaded.MCP.Servers["added"].IsEnabled() {
		t.Error("手編集したサーバの enabled が壊れました")
	}
}

// TestOptionsMCPConfigChangedBanner は起動後の config.json 変更の表示を固定する（§12.14）。
func TestOptionsMCPConfigChangedBanner(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	server, cfg := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	// P1-5a: 画面本体は Svelte が描くため、DTO の config_changed で固定する。
	const banner = `"config_changed":true`
	_, page := b.get("/options/mcp")
	if strings.Contains(page, banner) {
		t.Error("変更していないのに config.json 変更の表示が出ています")
	}

	// 起動後に config.json を書き換える（サーバ追加）。
	edited := `{"mcp": {"servers": {
	  "docs": {"transport": "http", "url": "https://example.com/mcp"},
	  "added": {"transport": "stdio", "command": "npx"}
	}}}`
	if err := os.WriteFile(cfg.ConfigPath, []byte(edited), 0o600); err != nil {
		t.Fatalf("config.json の書き換えに失敗しました: %v", err)
	}
	_, page = b.get("/options/mcp")
	if !strings.Contains(page, banner) {
		t.Error("config.json を変更しても表示が出ません")
	}
}

// TestOptionsMCPRefreshWhileRunActive は実行中 Run があるときの 409 を固定する（§12.3.2）。
func TestOptionsMCPRefreshWhileRunActive(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	cfg := newMCPTestConfig(t, body)
	server := newMCPTestServerWithActiveRun(t, cfg)
	b := newBrowser(t, server, "")
	b.load()

	resp, errBody := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("ステータス = %d, want 409", resp.StatusCode)
	}
	if !strings.Contains(string(errBody), "ターンを実行中は MCP の接続更新を行えません") {
		t.Errorf("409 の理由が JSON 応答にありません: %s", errBody)
	}
}

// newMCPTestServerWithActiveRun は実行中の Run を 1 本持つ状態でサーバを組み立てる。
func newMCPTestServerWithActiveRun(t *testing.T, cfg *config.Config) *httptest.Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := app.OpenStore(t.Context(), cfg, logger)
	if err != nil {
		t.Fatalf("永続化基盤の準備に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runs := run.New(run.Options{Base: context.Background(), MaxConcurrent: 1, Logger: logger})
	t.Cleanup(func() {
		runs.CancelAll()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = runs.Wait(ctx)
	})
	service, err := chat.New(chat.Options{
		Config:   cfg,
		Sessions: store.Sessions,
		Repos:    store.Repos,
		Models:   provider.NewModelsStoreDB(store.DB),
		Runs:     runs,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	// 実行中の Run を 1 本作る（Exec はキャンセルまで戻らない）。
	if err := runs.Start(run.StartInput{
		TurnID:    "turn-active",
		SessionID: "session-active",
		Meta:      run.Meta{TurnID: "turn-active"},
		Turn:      run.TurnState{ID: "turn-active", Seq: 1, Status: run.StatusRunning},
		Exec: func(ctx context.Context, _ *run.Emitter) run.Outcome {
			<-ctx.Done()
			return run.Outcome{Status: run.StatusError, Error: "停止しました"}
		},
	}); err != nil {
		t.Fatalf("Run の開始に失敗しました: %v", err)
	}

	manager := mcp.New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	srv, err := app.New(cfg, logger, app.Options{
		Store:        store,
		Chat:         service,
		MCP:          manager,
		FinalizeRuns: service.Finalize,
		OpenBrowser:  func(string) error { return nil },
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)
	return server
}

// TestOptionsMCPPageSeparated は MCP 設定が専用画面へ分かれていることを固定する。
func TestOptionsMCPPageSeparated(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	server, _ := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET /options/mcp のステータス = %d, want 200", status)
	}
	// P1-5a: h1・ナビ・更新ボタンは Svelte が描くため、shell と DTO で固定する。
	for _, want := range []string{"Freeman - MCP サーバの設定", `id="options-mcp-root"`, `<script type="application/json" id="initial-data">`, `"name":"docs"`} {
		if !strings.Contains(page, want) {
			t.Errorf("MCP 画面に %q がありません", want)
		}
	}

	// プロファイル設定の画面には MCP の節を出さない。
	_, providers := b.get("/options/providers")
	if strings.Contains(providers, "/options/mcp/refresh") {
		t.Error("プロファイル設定の画面に MCP の更新ボタンが残っています")
	}
}

// TestOptionsMCPRefreshAppliesWithoutRestart は「最新の状態に更新」の結果が再起動なしで
// 実行中のツール一覧と画面表示へ反映されることを固定する（D-MCP-5）。
func TestOptionsMCPRefreshAppliesWithoutRestart(t *testing.T) {
	mcpServer := mcptest.NewServer(t, nil)
	// 起動時の config.json にはサーバが無い（後から足す）。
	_, cfg := newMCPConfiguredServer(t, `{"mcp": {"servers": {}}}`, nil)
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if len(manager.Tools()) != 0 {
		t.Fatalf("起動時のツール数 = %d, want 0", len(manager.Tools()))
	}

	// 稼働中に config.json へサーバを追加する。
	edited := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "` + mcpServer.URL + `"}}}}`
	editedWithProvider, err := withTestProvider([]byte(edited))
	if err != nil {
		t.Fatalf("テスト設定の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(cfg.ConfigPath, editedWithProvider, 0o600); err != nil {
		t.Fatalf("config.json の書き換えに失敗しました: %v", err)
	}

	// 更新ボタンを押す（h.manager は起動時の Manager。画面の更新は同じ Manager を通る）。
	srv := httptest.NewServer(newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.MCP = manager
	}).Handler())
	t.Cleanup(srv.Close)
	b := newBrowser(t, srv, "")
	b.load()

	resp, _ := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", resp.StatusCode)
	}
	if got := len(manager.Tools()); got == 0 {
		t.Fatal("更新後にツールが公開されていません（再起動が必要なまま）")
	}
	status, jsonBody := b.getJSON("/options/mcp")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"state_label":"使用可能"`) {
		t.Errorf("GET JSON /options/mcp に状態が反映されていません: %d %s", status, jsonBody)
	}
	_, page := b.get("/options/mcp")
	if !strings.Contains(page, `"state_label":"使用可能"`) {
		t.Error("更新後の画面に状態が反映されていません")
	}
	if strings.Contains(page, `"config_changed":true`) {
		t.Error("MCP 更新後も config.json 変更の警告が残っています")
	}
}

// TestOptionsMCPRefreshFatalErrorSanitized は致命的失敗時に 502 の固定文言を返し、
// 内部パスや下位エラー文言を応答へ漏らさないことを固定する。
func TestOptionsMCPRefreshFatalErrorSanitized(t *testing.T) {
	body := `{"mcp": {"servers": {"docs": {"transport": "http", "url": "https://example.com/mcp"}}}}`
	server, cfg := newMCPConfiguredServer(t, body, nil)
	b := newBrowser(t, server, "")
	b.load()

	if err := os.WriteFile(cfg.ConfigPath, []byte("{壊れた_json"), 0o600); err != nil {
		t.Fatalf("config.json の書き換えに失敗しました: %v", err)
	}

	resp, errBody := b.postJSON("/options/mcp/refresh", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("ステータス = %d, want 502: %s", resp.StatusCode, errBody)
	}
	got := string(errBody)
	if !strings.Contains(got, `"error":"MCP の接続更新に失敗しました。"`) {
		t.Errorf("固定エラー文言がありません: %s", got)
	}
	if strings.Contains(got, cfg.ConfigPath) || strings.Contains(got, "invalid character") || strings.Contains(got, "壊れた") {
		t.Errorf("内部エラーやパスが応答に漏れています: %s", got)
	}
}

// TestOptionsMCPGetHasNoSideEffects は GET が config.json の生成やディレクトリ作成を
// 行わないことを固定する（レビュー指摘）。
func TestOptionsMCPGetHasNoSideEffects(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	cfg := config.Defaults(home)
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	// MCP サーバは起動時だけ設定し、ファイルは書かない（未存在のまま）。
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "https://example.com/mcp"},
	}
	server := newMCPTestServer(t, &cfg)
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET /options/mcp のステータス = %d, want 200", status)
	}
	if !strings.Contains(page, "docs") {
		t.Error("起動時の設定が画面に出ていません")
	}
	if _, err := os.Stat(cfg.ConfigPath); !os.IsNotExist(err) {
		t.Errorf("GET で config.json が作られました: %v", err)
	}
}
