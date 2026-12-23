package handler

import (
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/mcp"
	"freeman/internal/mcp/mcptest"
	"freeman/internal/tool"
	"freeman/internal/web/chat"

	"freeman/internal/i18n"
)

// newMCPManager はキャッシュを書いた状態で Manager を組み立てる（Load まで）。
//
// staleSHA に名前があれば、そのサーバだけ config_sha256 を別の値にして「キャッシュが古い」を作る。
func newMCPManager(t *testing.T, servers map[string]config.MCPServerConfig, cached map[string][]string, stale ...string) (*mcp.Manager, *config.Config) {
	t.Helper()
	home := t.TempDir()
	defaults := config.Defaults(home)
	cfg := &defaults
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	cfg.MCP.Servers = servers
	cfg.MCP.TimeoutMS = 2000
	t.Setenv(config.EnvHome, home)

	staleNames := make(map[string]struct{}, len(stale))
	for _, name := range stale {
		staleNames[name] = struct{}{}
	}
	cacheServers := make(map[string]mcptest.CacheServer, len(cached))
	for name, tools := range cached {
		sha := cfg.MCP.Servers[name].ConfigSHA256()
		if _, ok := staleNames[name]; ok {
			sha = "different"
		}
		cacheServers[name] = mcptest.CacheServer{ConfigSHA256: sha, Tools: tools}
	}
	mcptest.WriteCache(t, cfg.MCP.CacheFile, cacheServers)

	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	return manager, cfg
}

// TestNewMCPView は MCP の節の描画内容の組み立てを固定する（§12.14）。
func TestNewMCPView(t *testing.T) {
	// 接続できないサーバを混ぜ、unavailable と lastErr の表示を確かめる。
	manager, cfg := newMCPManager(t,
		map[string]config.MCPServerConfig{
			"docs":   {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
			"stale":  {Transport: "stdio", Command: "npx"},
			"broken": {Transport: "http", URL: "http://127.0.0.1:1/broken"},
		},
		map[string][]string{"docs": {"search_code"}, "stale": {"search_code"}, "broken": {"search_code"}},
		"stale",
	)
	// 接続失敗を作り、状態を unavailable にする（ツール呼び出しと同じ経路）。
	tools := manager.Tools()
	if len(tools) != 3 {
		t.Fatalf("ツール数 = %d, want 3", len(tools))
	}
	for _, item := range tools {
		if origin, ok := item.(tool.OriginProvider); ok && origin.Origin().MCP.Server == "broken" {
			if _, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{}); err != nil {
				t.Fatalf("Execute が失敗しました: %v", err)
			}
		}
	}

	settings := chat.MCPSettings{MaxTools: cfg.MCP.MaxTools, Servers: []chat.MCPServerSettings{
		{Name: "broken", Transport: "http", Target: "http://127.0.0.1:1/broken", Enabled: true},
		{Name: "docs", Transport: "http", Target: "http://127.0.0.1:1/mcp", Enabled: false},
		{Name: "stale", Transport: "stdio", Target: "npx", Enabled: true},
		{Name: "added", Transport: "stdio", Target: "node", Enabled: true},
	}}
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	if view == nil {
		t.Fatal("MCP の節が nil です")
	}
	if view.Counts.Cached != 3 || view.Counts.Published != 3 || view.Counts.Dropped != 0 {
		t.Errorf("Counts = %+v, want cached 3 / published 3 / dropped 0", view.Counts)
	}
	if view.MaxTools != cfg.MCP.MaxTools {
		t.Errorf("MaxTools = %d, want %d", view.MaxTools, cfg.MCP.MaxTools)
	}
	byName := map[string]optionsMCPServerView{}
	for _, server := range view.Servers {
		byName[server.Name] = server
	}

	if got := byName["broken"]; got.StateLabel != "失敗あり" || got.LastError == "" || got.PendingRestart {
		t.Errorf("broken = %+v, want 失敗あり・最終エラーあり・反映待ちの表示なし", got)
	}
	if got := byName["docs"]; got.StateLabel != "使用可能" || !got.Cached || got.Stale {
		t.Errorf("docs = %+v, want 使用可能", got)
	}
	if got := byName["docs"]; !got.PendingRestart {
		t.Error("config.json で無効にした docs に「「最新の状態に更新」で反映」がありません")
	}
	if got := byName["stale"]; !got.Stale || got.CachedTools != 1 {
		t.Errorf("stale = %+v, want キャッシュが古い・1 件", got)
	}
	// 起動時に無効だった（スナップショットに無い）サーバは no_cache 扱い。
	if got := byName["added"]; got.StateLabel != "未反映" || got.Cached || !got.PendingRestart {
		t.Errorf("added = %+v, want 未反映・反映待ち", got)
	}
}

// TestNewMCPViewTruncated は max_tools の打ち切り表示を固定する（§12.4 / §12.14）。
func TestNewMCPViewTruncated(t *testing.T) {
	defaults := config.Defaults(t.TempDir())
	cfg := &defaults
	cfg.MCP.MaxTools = 1
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	}
	cfg.MCP.TimeoutMS = 2000
	t.Setenv(config.EnvHome, cfg.Home)
	mcptest.WriteCache(t, cfg.MCP.CacheFile, map[string]mcptest.CacheServer{
		"docs": {ConfigSHA256: cfg.MCP.Servers["docs"].ConfigSHA256(), Tools: []string{"b", "a"}},
	})
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)

	settings := chat.MCPSettings{MaxTools: cfg.MCP.MaxTools, Servers: []chat.MCPServerSettings{
		{Name: "docs", Transport: "http", Target: "http://127.0.0.1:1/mcp", Enabled: true},
	}}
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	if view.Counts.Cached != 2 || view.Counts.Published != 1 || view.Counts.Dropped != 1 {
		t.Fatalf("Counts = %+v, want cached 2 / published 1 / dropped 1", view.Counts)
	}
	if got := view.Servers[0]; got.CachedTools != 2 || got.PublishedTools != 1 {
		t.Errorf("docs = %+v, want cached 2 / published 1", got)
	}
}

// TestNewMCPViewKeepsSecretsOut は env / headers の値を表示内容へ持ち込まないことを固定する（A45）。
func TestNewMCPViewKeepsSecretsOut(t *testing.T) {
	defaults := config.Defaults(t.TempDir())
	cfg := &defaults
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {
			Transport: "http",
			URL:       "https://example.com/mcp",
			Headers:   map[string]string{"Authorization": "Bearer ${DOCS_TOKEN}"},
			Env:       map[string]string{"TOKEN": "secret-value"},
		},
	}
	settings := chat.MCPSettings{Servers: []chat.MCPServerSettings{
		{Name: "docs", Transport: "http", Target: cfg.MCP.Servers["docs"].URL, Enabled: true},
	}}
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	rendered := strings.Join([]string{view.Servers[0].Name, view.Servers[0].Target}, " ")
	for _, secret := range []string{"secret-value", "Bearer", "DOCS_TOKEN", "Authorization"} {
		if strings.Contains(rendered, secret) {
			t.Errorf("描画内容に %q が含まれています: %s", secret, rendered)
		}
	}
}

// TestNewMCPViewEscapesEnabledAction は操作 URL のエスケープを固定する（§12.14）。
func TestNewMCPViewEscapesEnabledAction(t *testing.T) {
	defaults := config.Defaults(t.TempDir())
	cfg := &defaults
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	settings := chat.MCPSettings{Servers: []chat.MCPServerSettings{
		{Name: "a?b#c%d", Transport: "stdio", Target: "npx", Enabled: true},
		{Name: "plain", Transport: "http", Target: "https://example.com/mcp", Enabled: false},
	}}
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	want := []string{
		"/options/mcp/a%3Fb%23c%25d/enabled",
		"/options/mcp/plain/enabled",
	}
	for i, item := range view.Servers {
		if item.EnabledAction != want[i] {
			t.Errorf("%s の EnabledAction = %q, want %q", item.Name, item.EnabledAction, want[i])
		}
	}
}

// TestNewMCPViewConfigChanged は config.json 変更の表示を描画内容へ渡すことを固定する（§12.14）。
func TestNewMCPViewConfigChanged(t *testing.T) {
	defaults := config.Defaults(t.TempDir())
	cfg := &defaults
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if view := newMCPView(manager, chat.MCPSettings{}, "", i18n.LocaleJA); view.ConfigChanged {
		t.Error("変更なしなのに ConfigChanged = true")
	}
	if view := newMCPView(manager, chat.MCPSettings{ConfigChanged: true}, "", i18n.LocaleJA); !view.ConfigChanged {
		t.Error("変更ありなのに ConfigChanged = false")
	}
}
