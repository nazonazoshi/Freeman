package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/testutil"
)

// writeTestCache は指定のサーバ・ツールでキャッシュを書く。
func writeTestCache(t *testing.T, cfg *config.Config, servers map[string]cacheServer) {
	t.Helper()
	cache := newCacheFile()
	maps.Copy(cache.Servers, servers)
	if err := writeCache(cfg.MCP.CacheFile, cache); err != nil {
		t.Fatalf("キャッシュの作成に失敗しました: %v", err)
	}
}

// cachedServer はキャッシュ 1 件分を組み立てる。input_schema は固定の object。
func cachedServer(cfg *config.Config, name string, toolNames ...string) cacheServer {
	tools := make([]cacheTool, 0, len(toolNames))
	for _, toolName := range toolNames {
		tools = append(tools, cacheTool{
			Name:        toolName,
			Description: "説明 " + toolName,
			InputSchema: json.RawMessage(`{"type":"object"}`),
		})
	}
	return cacheServer{
		FetchedAt:    "2026-02-01T12:00:00Z",
		ConfigSHA256: cfg.MCP.Servers[name].ConfigSHA256(),
		Tools:        tools,
	}
}

// definitionNames はツール定義の名前を順に返す。
func definitionNames(manager *Manager) []string {
	names := make([]string, 0, len(manager.Definitions()))
	for _, definition := range manager.Definitions() {
		names = append(names, definition.Name)
	}
	return names
}

// TestLoadUsesCacheWithoutNetwork は起動時に通信せずキャッシュから定義を作ることを固定する（A41）。
func TestLoadUsesCacheWithoutNetwork(t *testing.T) {
	var requests atomic.Int32
	server := newHTTPTestServer(t, &requests, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{
		"docs": cachedServer(cfg, "docs", "search_code", "read.page"),
	})

	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("起動時に %d 回 MCP サーバへアクセスしました", got)
	}
	want := []string{"mcp__docs__read_page", "mcp__docs__search_code"}
	got := definitionNames(manager)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツール定義 = %v, want %v", got, want)
	}
	if manager.states["docs"].state != StateCached {
		t.Errorf("状態 = %s, want %s", manager.states["docs"].state, StateCached)
	}
	if !strings.Contains(logs.String(), "state=cached") {
		t.Errorf("起動ログに状態がありません: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "tools=2") {
		t.Errorf("起動ログにツール数がありません: %s", logs.String())
	}
}

// TestLoadWithoutCache はキャッシュが無ければツール 0 件で起動できることを固定する（R-MCP-1）。
func TestLoadWithoutCache(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(manager.Definitions()) != 0 {
		t.Errorf("ツール定義 = %v, want 空", manager.Definitions())
	}
	if manager.states["docs"].state != StateNoCache {
		t.Errorf("状態 = %s, want %s", manager.states["docs"].state, StateNoCache)
	}
	if !strings.Contains(logs.String(), "state=no_cache") {
		t.Errorf("起動ログに no_cache がありません: %s", logs.String())
	}
}

// TestLoadWithoutMCPSettings は mcp 未設定なら何もしないことを固定する（R-MCP-1）。
func TestLoadWithoutMCPSettings(t *testing.T) {
	cfg := testConfig(t, nil)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(manager.Definitions()) != 0 || len(manager.Statuses()) != 0 {
		t.Errorf("MCP 未設定なのに定義があります: %v", manager.Definitions())
	}
	if _, err := os.Stat(cfg.MCP.CacheFile); !os.IsNotExist(err) {
		t.Error("MCP 未設定なのにキャッシュが作られました")
	}
}

// TestLoadStaleCache は config_sha256 の不一致を起動ログに出すことを固定する（§12.8）。
func TestLoadStaleCache(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "stdio", Command: "npx", Args: []string{"-y", "docs"}},
	})
	stale := cachedServer(cfg, "docs", "read")
	stale.ConfigSHA256 = "different"
	writeTestCache(t, cfg, map[string]cacheServer{"docs": stale})

	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if !manager.states["docs"].stale {
		t.Error("キャッシュが古い判定になっていません")
	}
	if !strings.Contains(logs.String(), "state=cached_stale") {
		t.Errorf("起動ログに cached_stale がありません: %s", logs.String())
	}
	// 中身は使う（キャッシュは唯一の情報源）。
	if got := definitionNames(manager); len(got) != 1 || got[0] != "mcp__docs__read" {
		t.Errorf("ツール定義 = %v, want mcp__docs__read", got)
	}
}

// TestLoadBrokenCache は壊れたキャッシュを無視して起動できることを固定する（R-MCP-10）。
func TestLoadBrokenCache(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	path := cfg.MCP.CacheFile
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatalf("壊れたキャッシュの作成に失敗しました: %v", err)
	}

	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("壊れたキャッシュで Load が失敗しました: %v", err)
	}
	if len(manager.Definitions()) != 0 {
		t.Errorf("壊れたキャッシュからツールを作りました: %v", manager.Definitions())
	}
	if !strings.Contains(logs.String(), "MCP のキャッシュを無視して続行します") {
		t.Errorf("警告ログがありません: %s", logs.String())
	}
}

// TestLoadNameCollision はツール名の衝突が起動エラーになることを固定する（R-MCP-4）。
func TestLoadNameCollision(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"a": {Transport: "http", URL: "http://127.0.0.1:1/a", ToolPrefix: "my.server"},
		"b": {Transport: "http", URL: "http://127.0.0.1:1/b", ToolPrefix: "my_server"},
	})
	writeTestCache(t, cfg, map[string]cacheServer{
		"a": cachedServer(cfg, "a", "read"),
		"b": cachedServer(cfg, "b", "read"),
	})
	manager := New(cfg, discardLogger())
	err := manager.Load()
	if err == nil {
		t.Fatal("衝突が起動エラーになりませんでした")
	}
	if !strings.Contains(err.Error(), "mcp__my_server__read") {
		t.Errorf("エラーに衝突した名前がありません: %v", err)
	}
}

// TestDefinitionsMaxTools は max_tools の打ち切りが昇順の先頭からであることを固定する（§12.4）。
func TestDefinitionsMaxTools(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	cfg.MCP.MaxTools = 2
	writeTestCache(t, cfg, map[string]cacheServer{
		"docs": cachedServer(cfg, "docs", "c", "a", "b"),
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	want := []string{"mcp__docs__a", "mcp__docs__b"}
	got := definitionNames(manager)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツール定義 = %v, want %v", got, want)
	}
	if !strings.Contains(logs.String(), "max_tools") {
		t.Errorf("打ち切りの警告ログがありません: %s", logs.String())
	}
}

// TestLoadDisabledServer は enabled: false のサーバを無視することを固定する。
func TestLoadDisabledServer(t *testing.T) {
	disabled := false
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs":  {Transport: "http", URL: "http://127.0.0.1:1/mcp", Enabled: &disabled},
		"other": {Transport: "http", URL: "http://127.0.0.1:2/mcp"},
	})
	writeTestCache(t, cfg, map[string]cacheServer{
		"docs":  cachedServer(cfg, "docs", "read"),
		"other": cachedServer(cfg, "other", "read"),
	})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if got := definitionNames(manager); len(got) != 1 || got[0] != "mcp__other__read" {
		t.Fatalf("ツール定義 = %v, want mcp__other__read だけ", got)
	}
	if statuses := manager.Statuses(); len(statuses) != 1 || statuses[0].Name != "other" {
		t.Errorf("Statuses = %+v, want [other] だけ", statuses)
	}
}

// TestRefreshWritesCache は「接続して更新」でキャッシュが作られることを固定する（A49）。
func TestRefreshWritesCache(t *testing.T) {
	var requests atomic.Int32
	server := newHTTPTestServer(t, &requests, "search_code", "read.page")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)

	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v\nlog: %s", err, logs.String())
	}
	if requests.Load() == 0 {
		t.Error("Refresh がサーバへ接続していません")
	}
	// 実行中のツール定義もその場で反映する（D-MCP-5）。
	want := []string{"mcp__docs__read_page", "mcp__docs__search_code"}
	if got := definitionNames(manager); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Refresh 後のツール定義 = %v, want %v", got, want)
	}

	cache, err := readCache(cfg.MCP.CacheFile)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	entry, ok := cache.Servers["docs"]
	if !ok {
		t.Fatal("キャッシュに docs がありません")
	}
	if len(entry.Tools) != 2 {
		t.Fatalf("ツール数 = %d, want 2", len(entry.Tools))
	}
	if entry.ServerInfo.Name != "test-server" || entry.ProtocolVersion == "" {
		t.Errorf("サーバ情報が入っていません: %+v", entry)
	}
	if entry.ConfigSHA256 != cfg.MCP.Servers["docs"].ConfigSHA256() {
		t.Errorf("config_sha256 が一致しません: %s", entry.ConfigSHA256)
	}
	if entry.FetchedAt == "" {
		t.Error("fetched_at が入っていません")
	}

	// 再起動相当: 新しい Manager がキャッシュからツールを公開する。
	restarted := New(cfg, discardLogger())
	if err := restarted.Load(); err != nil {
		t.Fatalf("再起動相当の Load が失敗しました: %v", err)
	}
	wantRestarted := []string{"mcp__docs__read_page", "mcp__docs__search_code"}
	if got := definitionNames(restarted); strings.Join(got, ",") != strings.Join(wantRestarted, ",") {
		t.Fatalf("再起動後のツール定義 = %v, want %v", got, wantRestarted)
	}
}

// TestCacheFileFromConfig は mcp.cache_file の指定先で読み書きすることを固定する（§12.4）。
func TestCacheFileFromConfig(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom", "cache.json")
	server := newHTTPTestServer(t, nil, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	cfg.MCP.CacheFile = custom
	writeConfigFile(t, cfg)

	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v\nlog: %s", err, logs.String())
	}
	if _, err := os.Stat(custom); err != nil {
		t.Fatalf("指定した mcp.cache_file にキャッシュがありません: %v", err)
	}
	// 既定パスには書かない。
	if _, err := os.Stat(config.DefaultMCPCacheFile(cfg.Home)); !os.IsNotExist(err) {
		t.Error("mcp.cache_file の指定を無視して既定パスへ書き込んでいます")
	}

	// 再起動相当: 指定パスのキャッシュからツール定義を読む。
	restarted := New(cfg, discardLogger())
	if err := restarted.Load(); err != nil {
		t.Fatalf("再起動相当の Load が失敗しました: %v", err)
	}
	if got := definitionNames(restarted); len(got) != 1 || got[0] != "mcp__docs__search_code" {
		t.Fatalf("ツール定義 = %v, want mcp__docs__search_code", got)
	}
}

// TestRefreshConfigValidation は config.json の検証失敗で中断することを固定する（§12.3.2）。
func TestRefreshConfigValidation(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	// config.json を壊しておく（transport が未対応）。providers は書いた内容だけが使われる。
	writeRawConfigFile(t, cfg, `{"default_provider": "opencode-go", "providers": {"opencode-go": {"protocol": "openai-chat", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 300}}, "mcp": {"servers": {"docs": {"transport": "sse"}}}}`)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	err := manager.Refresh(t.Context())
	if err == nil {
		t.Fatal("config.json の検証失敗がエラーになりませんでした")
	}
	if !strings.Contains(err.Error(), "transport") {
		t.Errorf("エラーに検証の理由がありません: %v", err)
	}
	if _, statErr := os.Stat(cfg.MCP.CacheFile); !os.IsNotExist(statErr) {
		t.Error("検証失敗なのにキャッシュが作られました")
	}
}

// TestRefreshWithoutServers は servers が空なら全ツールを公開しないことを固定する。
func TestRefreshWithoutServers(t *testing.T) {
	cfg := testConfig(t, nil)
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	if got := definitionNames(manager); len(got) != 0 {
		t.Errorf("ツール定義 = %v, want 空", got)
	}
}

// TestRefreshRemovesServer は config.json から外したサーバを実行中に取り外し、
// キャッシュと接続も残さないことを固定する（D-MCP-5）。
func TestRefreshRemovesServer(t *testing.T) {
	keep := newHTTPTestServer(t, nil, "search_code")
	drop := newHTTPTestServer(t, nil, "read_page")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"keep": {Transport: "http", URL: keep.URL},
		"drop": {Transport: "http", URL: drop.URL},
	})
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	if _, err := manager.connect(t.Context(), "drop", ""); err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	// config.json から drop を外す。
	edited := *cfg
	edited.MCP.Servers = map[string]config.MCPServerConfig{
		"keep": cfg.MCP.Servers["keep"],
	}
	writeConfigFile(t, &edited)
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}

	want := []string{"mcp__keep__search_code"}
	if got := definitionNames(manager); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツール定義 = %v, want %v", got, want)
	}
	if _, ok := manager.session("drop"); ok {
		t.Error("外したサーバの接続が残っています")
	}
	if statuses := manager.Statuses(); len(statuses) != 1 || statuses[0].Name != "keep" {
		t.Errorf("Statuses = %+v, want keep だけ", statuses)
	}
	cache, err := readCache(cfg.MCP.CacheFile)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	if _, ok := cache.Servers["drop"]; ok {
		t.Error("外したサーバのキャッシュが残っています")
	}
}

// TestRefreshUnreachableServer は接続失敗を結果に残し、キャッシュを壊さないことを固定する。
func TestRefreshUnreachableServer(t *testing.T) {
	var requests atomic.Int32
	server := newHTTPTestServer(t, &requests, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs":   {Transport: "http", URL: server.URL},
		"broken": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	writeConfigFile(t, cfg)
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	// 接続できなくても他は更新を続ける（エラーは致命的な失敗だけ）。
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	result, ok := manager.LastRefresh()
	if !ok || !result.Failed() {
		t.Fatalf("更新結果 = %+v, want 失敗を含む", result)
	}
	if len(result.Servers) != 2 {
		t.Fatalf("更新結果のサーバ数 = %d, want 2", len(result.Servers))
	}
	byName := map[string]RefreshServer{}
	for _, server := range result.Servers {
		byName[server.Name] = server
	}
	if byName["broken"].Err == "" {
		t.Errorf("broken の失敗理由がありません: %+v", result.Servers)
	}
	if byName["docs"].Err != "" || byName["docs"].Tools != 1 {
		t.Errorf("docs の結果 = %+v, want 成功・1 件", byName["docs"])
	}
	if !strings.Contains(logs.String(), "state=unavailable") {
		t.Errorf("失敗のログがありません: %s", logs.String())
	}
	// 接続できたサーバのキャッシュは残る。
	cache, readErr := readCache(cfg.MCP.CacheFile)
	if readErr != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", readErr)
	}
	if _, ok := cache.Servers["docs"]; !ok {
		t.Error("接続できたサーバのキャッシュがありません")
	}
	if _, ok := cache.Servers["broken"]; ok {
		t.Error("接続できなかったサーバのキャッシュが作られました")
	}
}

// TestRefreshKeepsOldCacheOnFailure は失敗したサーバの既存キャッシュを残すことを固定する。
func TestRefreshKeepsOldCacheOnFailure(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"broken": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	writeConfigFile(t, cfg)
	writeTestCache(t, cfg, map[string]cacheServer{"broken": cachedServer(cfg, "broken", "read")})

	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	cache, err := readCache(cfg.MCP.CacheFile)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	if len(cache.Servers["broken"].Tools) != 1 {
		t.Error("失敗したサーバの既存キャッシュが消えました")
	}
}

// TestConnectReusesSession は接続を使い回し、initialize を繰り返さないことを固定する（A47）。
func TestConnectReusesSession(t *testing.T) {
	var requests atomic.Int32
	server := newHTTPTestServer(t, &requests, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)

	first, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("1 回目の接続に失敗しました: %v\nlog: %s", err, logs.String())
	}
	after := requests.Load()
	if after == 0 {
		t.Fatal("接続してもリクエストがありません")
	}
	second, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("2 回目の接続に失敗しました: %v", err)
	}
	if first != second {
		t.Error("2 回目で接続が作り直されました")
	}
	if got := requests.Load(); got != after {
		t.Errorf("2 回目で %d 件のリクエストが増えました（initialize のやり直し）", got-after)
	}
	if manager.states["docs"].state != StateConnected {
		t.Errorf("状態 = %s, want %s", manager.states["docs"].state, StateConnected)
	}

	// Close 後は保持しているセッションが無い。
	manager.Close()
	if _, ok := manager.session("docs"); ok {
		t.Error("Close してもセッションが残っています")
	}
}

// TestConnectUnavailable は接続失敗を unavailable にして再試行できることを固定する（R-MCP-13）。
func TestConnectUnavailable(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"broken": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if _, err := manager.connect(t.Context(), "broken", ""); err == nil {
		t.Fatal("接続失敗がエラーになりませんでした")
	}
	if manager.states["broken"].state != StateUnavailable {
		t.Errorf("状態 = %s, want %s", manager.states["broken"].state, StateUnavailable)
	}
	if manager.states["broken"].lastErr == "" {
		t.Error("失敗理由が残っていません")
	}
	if !strings.Contains(logs.String(), "state=unavailable") {
		t.Errorf("失敗のログがありません: %s", logs.String())
	}
	// 次回の呼び出しで再試行する（失敗してもプロセスは落ちない）。
	if _, err := manager.connect(t.Context(), "broken", ""); err == nil {
		t.Fatal("再試行が行われていません")
	}
}

// TestConnectUnknownServer は未設定のサーバを引いたときのエラーを固定する。
func TestConnectUnknownServer(t *testing.T) {
	cfg := testConfig(t, nil)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if _, err := manager.connect(t.Context(), "missing", ""); err == nil {
		t.Fatal("未設定のサーバが接続できてしまいました")
	}
}

// TestHTTPHeadersAreExpanded は http のヘッダの "${VAR}" 展開を固定する（§12.12）。
func TestHTTPHeadersAreExpanded(t *testing.T) {
	var got atomic.Value
	server := httptest.NewServer(recordAuthorization(newHTTPHandler(t, "search_code"), &got))
	t.Cleanup(server.Close)
	t.Setenv("MCP_TEST_TOKEN", "secret-token")

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {
			Transport: "http",
			URL:       server.URL,
			Headers:   map[string]string{"Authorization": "Bearer ${MCP_TEST_TOKEN}"},
		},
	})
	writeConfigFile(t, cfg)
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v\nlog: %s", err, logs.String())
	}
	if got, _ := got.Load().(string); got != "Bearer secret-token" {
		t.Fatalf("Authorization = %q, want Bearer secret-token", got)
	}
	// 秘密情報はログ・キャッシュに出さない（R-MCP-8）。
	if strings.Contains(logs.String(), "secret-token") {
		t.Errorf("ログにヘッダの値が出ています: %s", logs.String())
	}
	data, err := os.ReadFile(cfg.MCP.CacheFile)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), "secret-token") {
		t.Errorf("キャッシュにヘッダの値が出ています: %s", data)
	}
}

// TestRefreshKeepsConnectedSession は Refresh が遅延接続の状態を壊さないことを固定する（A48）。
func TestRefreshKeepsConnectedSession(t *testing.T) {
	server := newHTTPTestServer(t, nil, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v\nlog: %s", err, logs.String())
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v\nlog: %s", err, logs.String())
	}
	current, ok := manager.session("docs")
	if !ok {
		t.Fatal("Refresh で接続が失われました")
	}
	if current != conn {
		t.Error("Refresh で接続が作り直されました")
	}
	if manager.states["docs"].state != StateConnected {
		t.Errorf("状態 = %s, want %s", manager.states["docs"].state, StateConnected)
	}
}

// TestStdioRefreshAndReload は stdio サーバの接続とキャッシュ生成を固定する（A39 の前半）。
func TestStdioRefreshAndReload(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env:       map[string]string{helperEnv: "1"},
		},
	})
	writeConfigFile(t, cfg)
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v\nlog: %s", err, logs.String())
	}

	restarted := New(cfg, discardLogger())
	if err := restarted.Load(); err != nil {
		t.Fatalf("再起動相当の Load が失敗しました: %v", err)
	}
	want := []string{"mcp__helper__echo", "mcp__helper__search_code"}
	if got := definitionNames(restarted); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツール定義 = %v, want %v", got, want)
	}
	if found, ok := restarted.Lookup("mcp__helper__search_code"); !ok || found.Tool != "search.code" {
		t.Errorf("逆引き = %+v, want 元のツール名 search.code", found)
	}
}

// TestStdioConnectClosesChild は Close で stdio の子プロセスを残さないことを固定する（R-MCP-6）。
func TestStdioConnectClosesChild(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {Transport: "stdio", Command: os.Args[0], Env: map[string]string{helperEnv: "1"}},
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	conn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v\nlog: %s", err, logs.String())
	}
	if conn.command == nil || conn.command.Process == nil {
		t.Fatal("stdio の子プロセスが保持されていません")
	}
	pid := conn.command.Process.Pid
	manager.Close()
	if _, ok := manager.session("helper"); ok {
		t.Error("Close してもセッションが残っています")
	}
	// プロセスグループが残っていない（kill(-pgid, 0) が ESRCH になる）。
	if !waitProcessGroupGone(t, pid) {
		t.Fatalf("子プロセスのグループが残っています: pgid=%d", pid)
	}
}

// TestStdioCloseKillsGrandchild は孫プロセスまで止めることを固定する（R-MCP-6）。
func TestStdioCloseKillsGrandchild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env:       map[string]string{helperEnv: "1", helperGrandchildPIDEnv: pidFile},
		},
	})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	conn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v\nlog: %s", err, logs.String())
	}
	grandchildPID := readPIDFile(t, pidFile)
	manager.Close()
	if !waitProcessGroupGone(t, conn.command.Process.Pid) {
		t.Fatalf("子プロセスのグループが残っています: pgid=%d", conn.command.Process.Pid)
	}
	if !waitProcessGone(t, grandchildPID) {
		t.Fatalf("孫プロセスが残っています: pid=%d", grandchildPID)
	}
}

// readPIDFile は PID ファイルを読む。ヘルパーが書くまで待つ。
func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	var pid int
	ok := testutil.EventuallyWithin(5*time.Second, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		value, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if convErr != nil {
			return false
		}
		pid = value
		return true
	})
	if !ok {
		t.Fatalf("孫プロセスの PID ファイルが作られませんでした: %s", path)
	}
	return pid
}

// waitProcessGroupGone はプロセスグループが消えるまで最大 5 秒待つ。
func waitProcessGroupGone(t *testing.T, pgid int) bool {
	t.Helper()
	return testutil.EventuallyWithin(5*time.Second, func() bool {
		return !testutil.ProcessGroupAlive(pgid)
	})
}

// waitProcessGone はプロセスが消えるまで最大 5 秒待つ。
func waitProcessGone(t *testing.T, pid int) bool {
	t.Helper()
	return testutil.EventuallyWithin(5*time.Second, func() bool {
		return !testutil.ProcessAlive(pid)
	})
}

// openServerConns はサーバ側の接続の開閉を数える（ConnState のフック）。
type openServerConns struct {
	mu     sync.Mutex
	n      int
	opened int
}

// state は接続の状態遷移で開いている本数を更新する。
func (c *openServerConns) state(_ net.Conn, state http.ConnState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch state {
	case http.StateNew:
		c.n++
		c.opened++
	case http.StateClosed, http.StateHijacked:
		c.n--
	}
}

// count は開いている接続の本数を返す。
func (c *openServerConns) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// total はこれまでに開いた接続の本数を返す（計数が働いたことの確認用）。
func (c *openServerConns) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opened
}

// TestDialTimeoutClosesHTTPConnection は initialize に応答しないサーバへの接続で
// TCP 接続とアイドル接続が残らないことを固定する（R-MCP-16 / B5）。
//
// サーバは実際の MCP サーバと同じくリクエスト本文を読み切ってから応答せずに待つ。
// 本文を読み切ると net/http が切断の監視を始めるため、クライアント側の取り消しが
// ハンドラの ctx 終了として観測できる。なお dial 自体は SDK の再試行で数秒かかる。
//
// 期限は 2 経路ある。initialize は connectCtx（timeout_ms）で打ち切り、期限の無い
// リクエスト（単独 SSE）は tripper の応答ヘッダ期限（max(call_timeout_ms, timeout_ms)）で
// 打ち切る。ここでは後者が先に発火しない設定（call_timeout_ms を 60 秒）で、
// 失敗した接続がアイドルでも残らないことを接続数で確かめる。
func TestDialTimeoutClosesHTTPConnection(t *testing.T) {
	completed := make(chan struct{}, 8)
	release := make(chan struct{})
	open := &openServerConns{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
			completed <- struct{}{}
		case <-release:
		}
	}))
	// 接続が残っていないことをサーバ側で数える。
	server.Config.ConnState = open.state
	server.Start()
	t.Cleanup(server.Close)
	// 軽減策が壊れてもハンドラを解放してサーバを閉じられるようにする（後勝ちで先に実行）。
	t.Cleanup(func() { close(release) })

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		// call_timeout_ms を timeout_ms より十分長くし、期限を connectCtx 側にする。
		"silent": {Transport: "http", URL: server.URL, CallTimeoutMS: 60000},
	})
	// 接続のタイムアウトを短くしてテストを速くする。
	cfg.MCP.TimeoutMS = 200
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	// 同時に 3 回試す（SDK の再試行で 1 回あたり数秒かかるため直列にはしない）。
	const attempts = 3
	errs := make(chan error, attempts)
	for range attempts {
		go func() {
			_, err := manager.dial(t.Context(), manager.settings.servers[0], manager.settings)
			errs <- err
		}()
	}
	for range attempts {
		if err := <-errs; err == nil {
			t.Fatal("応答しないサーバへの接続が成功しました")
		}
	}
	// ハンドラが完了した＝接続が切れた、を期限付きで確認する。
	deadline := time.After(10 * time.Second)
	for i := range attempts {
		select {
		case <-completed:
		case <-deadline:
			t.Fatalf("%d 回目の接続が解放されませんでした（サーバのハンドラが動いたまま）", i+1)
		}
	}
	// 期限で失敗した接続はアイドルでも残らない（失敗経路がアイドル接続を閉じる）。
	if open.total() == 0 {
		t.Fatal("接続を数えられていません（ConnState のフックが働いていない）")
	}
	if !testutil.EventuallyWithin(10*time.Second, func() bool { return open.count() == 0 }) {
		t.Fatalf("期限で失敗した接続が %d 本残っています", open.count())
	}
}

// TestHTTPClientSetsResponseHeaderDeadline は、期限の無いリクエストが応答ヘッダの期限で
// 打ち切られることを固定する（R-MCP-16 / B5）。
//
// tools/call と initialize は ctx の期限が先に来るため、ヘッダ期限が先に発火するのは
// 期限の無いリクエスト（単独 SSE）だけである。ここでは tripper を直接使い、ctx に期限の
// 無いリクエストを応答しないサーバへ送る。期限は call_timeout_ms（300ms）で、
// timeout_ms（100ms）より長い側が使われることを経過時間で確かめる。
func TestHTTPClientSetsResponseHeaderDeadline(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	manager := New(testConfig(t, nil), discardLogger())
	serverDef := Server{Name: "sse", Transport: "http", URL: server.URL, CallTimeout: 300 * time.Millisecond}
	client, _ := manager.httpClient(serverDef, settings{timeout: 100 * time.Millisecond})

	started := time.Now()
	// 期限が無いとリクエストは止まったままになるため、待ち過ぎたら失敗にする。
	errs := make(chan error, 1)
	go func() {
		response, err := client.Get(server.URL)
		if response != nil {
			_ = response.Body.Close()
		}
		errs <- err
	}()
	var err error
	select {
	case err = <-errs:
	case <-time.After(10 * time.Second):
		t.Fatal("応答ヘッダの期限が無く、期限無しリクエストが止まりませんでした")
	}
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("応答しないサーバへの期限無しリクエストが成功しました")
	}
	if !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("エラー = %v, want 応答ヘッダの期限切れ", err)
	}
	if elapsed < 200*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("call_timeout_ms（300ms）で打ち切られていません: %s", elapsed)
	}
	t.Logf("期限無しリクエスト: %s で応答ヘッダの期限切れ", elapsed)
}

// TestHTTPSkipsStandaloneSSE は単独 SSE を既定で張らないことと、設定で戻せることを
// 固定する（D-MCP-10 / B6）。
//
// Freeman はサーバ起点のメッセージを解釈しないため、接続後の GET（単独 SSE）は送らない。
// 無効にしても tools/call は POST の応答で動く（event ID を持つ per-call SSE は SDK が再開する）。
// SDK v1.9.1 はプロトコル版 2026-07-28 以上を交渉すると単独 SSE 自体を廃止するため、
// ここでは server/discover を失敗させて initialize（2025-11-25）へフォールバックさせ、
// GET の有無を見る。
func TestHTTPSkipsStandaloneSSE(t *testing.T) {
	tests := []struct {
		name    string
		disable bool
		wantGET bool
	}{
		{name: "既定は単独 SSE を張らない", disable: true},
		{name: "false で戻せる", disable: false, wantGET: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			counter := &methodCounter{}
			handler := newToolServerHandler(t, noopToolHandler)
			// 最新のプロトコルを交渉すると SDK が単独 SSE を張らないため、
			// server/discover を失敗させて initialize へフォールバックさせる。
			handler = overrideJSONRPCMethod(handler, "server/discover",
				func(w http.ResponseWriter, id json.RawMessage) {
					writeJSONRPCError(w, id, -32601, "method not found")
				})
			server := httptest.NewServer(countHTTPMethods(handler, counter))
			t.Cleanup(server.Close)

			cfg := testConfig(t, map[string]config.MCPServerConfig{
				"docs": {Transport: "http", URL: server.URL},
			})
			cfg.MCP.DisableStandaloneSSE = test.disable
			writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
			manager := New(cfg, discardLogger())
			if err := manager.Load(); err != nil {
				t.Fatalf("Load が失敗しました: %v", err)
			}
			t.Cleanup(manager.Close)
			conn, err := manager.connect(t.Context(), "docs", "")
			if err != nil {
				t.Fatalf("接続に失敗しました: %v", err)
			}
			if got := manager.settings.disableStandaloneSSE; got != test.disable {
				t.Fatalf("settings の disableStandaloneSSE = %v, want %v", got, test.disable)
			}
			if got := conn.protocolVersion(); got != "2025-11-25" {
				t.Fatalf("交渉したプロトコル = %q, want 2025-11-25（この版で単独 SSE が意味を持つ）", got)
			}

			// 単独 SSE の GET は接続直後に非同期で張られる。少し待って有無を確かめる。
			sendsGET := func() bool { return counter.snapshot()["http:GET"] > 0 }
			if test.wantGET {
				if !testutil.EventuallyWithin(5*time.Second, sendsGET) {
					t.Error("false なのに単独 SSE の GET が届きません")
				}
			} else if testutil.EventuallyWithin(500*time.Millisecond, sendsGET) {
				t.Error("単独 SSE の GET が届きました（無効化されていません）")
			}

			callCtx, cancel := manager.callContext(t.Context(), "docs")
			defer cancel()
			result, err := conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
			if err != nil {
				t.Fatalf("callTool が失敗しました: %v", err)
			}
			if outcome := flattenResult("mcp__docs__search_code", result, manager.maxMessageBytes()); outcome.Failed {
				t.Fatalf("Outcome = %+v, want 成功", outcome)
			}
		})
	}
}

// TestHTTPHeaderDeadlineAllowsSlowJSONResponse は、call_timeout_ms 以内に完了する遅い応答が
// 応答ヘッダの期限で落ちないことを固定する（R-MCP-16 / B5）。
//
// JSON モードでは応答ヘッダはツールの完了後に（本文と同時に）返る。期限を timeout_ms
// （initialize 用の短い値）にすると、正当な長い呼び出しが "timeout awaiting response
// headers" で落ちるため、max(call_timeout_ms, timeout_ms) にしている。
func TestHTTPHeaderDeadlineAllowsSlowJSONResponse(t *testing.T) {
	const (
		// initialize の期限（timeout_ms）。ヘッダ期限にこれを使うと下の遅延で落ちる。
		initializeTimeoutMS = 200
		callTimeoutMS       = 3000
	)
	responseDelay := 700 * time.Millisecond
	server := httptest.NewServer(overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(w http.ResponseWriter, _ *http.Request, call toolCall) {
			// ヘッダも本文もツールの完了後に返す（JSON モードの実際の並び）。
			time.Sleep(responseDelay)
			writeJSONToolResult(w, call.id, "遅い結果")
		}))
	t.Cleanup(server.Close)

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL, CallTimeoutMS: callTimeoutMS},
	})
	cfg.MCP.TimeoutMS = initializeTimeoutMS
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	callCtx, cancel := manager.callContext(t.Context(), "docs")
	defer cancel()
	started := time.Now()
	result, err := conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("call_timeout_ms 以内の応答が失敗しました（ヘッダ期限で落ちていないか）: %v", err)
	}
	if elapsed := time.Since(started); elapsed < responseDelay {
		t.Fatalf("応答より先に戻りました: %s", elapsed)
	}
	if outcome := flattenResult("mcp__docs__search_code", result, manager.maxMessageBytes()); outcome.Text != "遅い結果" {
		t.Fatalf("Text = %q, want %q", shorten(outcome.Text, 80), "遅い結果")
	}
}

// TestHTTPHeaderDeadlineDoesNotCoverBody は、ヘッダだけ返して本文を返さないサーバで、
// 呼び出しがヘッダ期限ではなく call_timeout_ms の期限で戻ることを固定する（R-MCP-16）。
//
// ResponseHeaderTimeout が効くのはヘッダが届くまでの間だけである。ヘッダが届いた後の停止は
// ctx（call_timeout_ms）でしか打ち切れない。この範囲の限定は §8 に残している。
func TestHTTPHeaderDeadlineDoesNotCoverBody(t *testing.T) {
	const callTimeoutMS = 300
	server := httptest.NewServer(overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(w http.ResponseWriter, r *http.Request, _ toolCall) {
			// ヘッダだけ返し、本文は書かない（ツールが結果を組み立てたまま止まった状態）。
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
		}))
	t.Cleanup(server.Close)

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL, CallTimeoutMS: callTimeoutMS},
	})
	// ヘッダ期限（max(call_timeout_ms, timeout_ms) = 10 秒）を call_timeout_ms より十分長くする。
	cfg.MCP.TimeoutMS = 10000
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	callCtx, cancel := manager.callContext(t.Context(), "docs")
	defer cancel()
	started := time.Now()
	_, err = conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("本文が返らない呼び出しが成功しました")
	}
	if callCtx.Err() != context.DeadlineExceeded {
		t.Fatalf("callCtx の期限 = %v, want context.DeadlineExceeded", callCtx.Err())
	}
	if elapsed < 200*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("call_timeout_ms（300ms）で戻っていません: %s（ヘッダ期限は 10 秒）", elapsed)
	}
	t.Logf("ヘッダのみで本文が無い応答: %s で期限切れ（ヘッダ期限は 10 秒）: %v", elapsed, err)
}

// TestHeaderRoundTripperCloseInFlightCancelsRequest は接続失敗時の取り消しを固定する。
//
// SDK v1.9.1 は initialize に失敗しても HTTP 接続を閉じないため、Freeman 側で
// 送信中のリクエストを取り消して接続を解放する（上流修正待ちの軽減策）。
func TestHeaderRoundTripperCloseInFlightCancelsRequest(t *testing.T) {
	// 応答しないサーバ。本文を読み切らないと net/http は切断を検知しないため、
	// ここではクライアント側の取り消しだけを確かめる。
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	tripper := newHeaderRoundTripper(nil, nil, 0)
	client := &http.Client{Transport: tripper}
	errs := make(chan error, 1)
	go func() {
		_, err := client.Post(server.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0"}`))
		errs <- err
	}()
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		tripper.mu.Lock()
		defer tripper.mu.Unlock()
		return len(tripper.inFlight) == 1
	}) {
		t.Fatal("リクエストが追跡されていません")
	}

	tripper.closeInFlight()
	select {
	case err := <-errs:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("エラー = %v, want context.Canceled（取り消しで終わる）", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closeInFlight でリクエストが取り消されませんでした")
	}
}

// TestHeaderRoundTripperTracksRequests は送信中リクエストの追跡と解除を固定する。
func TestHeaderRoundTripperTracksRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	tripper := newHeaderRoundTripper(nil, nil, 0)
	response, err := (&http.Client{Transport: tripper}).Get(server.URL)
	if err != nil {
		t.Fatalf("リクエストが失敗しました: %v", err)
	}
	// 応答本文を読んでいる間は追跡対象に残る。
	tripper.mu.Lock()
	inFlight := len(tripper.inFlight)
	tripper.mu.Unlock()
	if inFlight != 1 {
		t.Fatalf("送信中リクエスト数 = %d, want 1", inFlight)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	if err := response.Body.Close(); err != nil {
		t.Fatalf("本文のクローズに失敗しました: %v", err)
	}
	tripper.mu.Lock()
	inFlight = len(tripper.inFlight)
	tripper.mu.Unlock()
	if inFlight != 0 {
		t.Fatalf("本文を閉じても追跡が残っています: %d", inFlight)
	}
}

// TestExpandVars は "${VAR}" の展開を固定する（§12.12）。
func TestExpandVars(t *testing.T) {
	t.Setenv("MCP_TEST_SET", "value")
	tests := []struct {
		name   string
		value  string
		want   string
		warned bool
	}{
		{name: "設定済み", value: "Bearer ${MCP_TEST_SET}", want: "Bearer value"},
		{name: "未設定は空文字", value: "x${MCP_TEST_MISSING}y", want: "xy", warned: true},
		{name: "閉じない括弧はそのまま", value: "x${MCP_TEST_SET", want: "x${MCP_TEST_SET"},
		{name: "展開なし", value: "plain", want: "plain"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			warned := false
			got := expandVars(test.value, func(string) { warned = true })
			if got != test.want {
				t.Fatalf("expandVars(%q) = %q, want %q", test.value, got, test.want)
			}
			if warned != test.warned {
				t.Errorf("警告 = %v, want %v", warned, test.warned)
			}
		})
	}
}

// TestChildEnvKeepsParent は env が親の環境を置き換えないことを固定する。
func TestChildEnvKeepsParent(t *testing.T) {
	t.Setenv("MCP_TEST_PARENT", "parent")
	env := childEnv(map[string]string{"MCP_TEST_CHILD": "child"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "MCP_TEST_PARENT=parent") {
		t.Error("親の環境変数が引き継がれていません")
	}
	if !strings.Contains(joined, "MCP_TEST_CHILD=child") {
		t.Error("追加の環境変数が入っていません")
	}
}

// TestRefreshKeepsStateOnNameConflict はツール名の衝突で適用が失敗したとき、
// 設定・状態・ツール定義のどれも変えないことを固定する（レビュー指摘）。
func TestRefreshKeepsStateOnNameConflict(t *testing.T) {
	first := newHTTPTestServer(t, nil, "search_code")
	second := newHTTPTestServer(t, nil, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"a": {Transport: "http", URL: first.URL},
		"b": {Transport: "http", URL: second.URL, ToolPrefix: "a"},
	})
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	// 起動時はキャッシュが無いので衝突しない。起動後に衝突するキャッシュを置いて Refresh する。
	before := manager.ToolCounts()

	// a と b は同じ prefix・同じツール名なので mcp__a__search_code が衝突する。
	cache := map[string]cacheServer{
		"a": cachedServer(cfg, "a", "search_code"),
		"b": {ConfigSHA256: cfg.MCP.Servers["b"].ConfigSHA256(), Tools: []cacheTool{{Name: "search_code"}}},
	}
	writeTestCache(t, cfg, cache)
	err := manager.Refresh(t.Context())
	if err == nil {
		t.Fatal("ツール名の衝突がエラーになりませんでした")
	}
	if got := manager.ToolCounts(); got != before {
		t.Errorf("失敗後にツール数が変わりました: %+v, want %+v", got, before)
	}
	if got := definitionNames(manager); len(got) != 0 {
		t.Errorf("失敗後にツール定義が変わりました: %v", got)
	}
}

// TestInstallDowngradesConnectedWithoutCache は接続済みでもキャッシュが無くなれば
// no_cache へ戻すことを固定する（レビュー指摘）。
func TestInstallDowngradesConnectedWithoutCache(t *testing.T) {
	server := newHTTPTestServer(t, nil, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if _, err := manager.connect(t.Context(), "docs", ""); err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	if manager.states["docs"].state != StateConnected {
		t.Fatalf("状態 = %s, want connected", manager.states["docs"].state)
	}

	// キャッシュが空の状態で install する（キャッシュ破損相当）。
	manager.mu.Lock()
	err := manager.install([]Server{manager.states["docs"].server}, *newCacheFile())
	manager.mu.Unlock()
	if err != nil {
		t.Fatalf("install が失敗しました: %v", err)
	}
	if got := manager.states["docs"].state; got != StateNoCache {
		t.Errorf("状態 = %s, want no_cache", got)
	}
	if len(manager.Tools()) != 0 {
		t.Errorf("キャッシュ無しでツールを公開しています: %v", definitionNames(manager))
	}
}
