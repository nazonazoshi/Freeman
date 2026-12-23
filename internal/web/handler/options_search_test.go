package handler

import (
	"io"
	"log/slog"
	"testing"

	"freeman/internal/config"
	"freeman/internal/mcp"
	"freeman/internal/mcp/mcptest"
	"freeman/internal/web/chat"

	"freeman/internal/i18n"
)

// newLoadedManager はキャッシュを書いた設定で Manager を Load まで進める。
func newLoadedManager(t *testing.T, cfg *config.Config, cached map[string][]string) *mcp.Manager {
	t.Helper()
	t.Setenv(config.EnvHome, cfg.Home)
	cacheServers := make(map[string]mcptest.CacheServer, len(cached))
	for name, tools := range cached {
		cacheServers[name] = mcptest.CacheServer{
			ConfigSHA256: cfg.MCP.Servers[name].ConfigSHA256(),
			Tools:        tools,
		}
	}
	mcptest.WriteCache(t, cfg.MCP.CacheFile, cacheServers)
	manager := mcp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	return manager
}

// mcpDTO は描画内容を DTO へ変換する（P1-5a: 表示は Svelte が描く）。
func mcpDTO(view *optionsMCPView) optionsMCPSectionDTO {
	dto := newOptionsMCPDTO(optionsMCPPageView{MCP: view}, "", "token")
	if dto.MCP == nil {
		return optionsMCPSectionDTO{}
	}
	return *dto.MCP
}

// TestNewMCPViewSearchMode は search モードの 3 値表示と注記を固定する（R-TS-16）。
func TestNewMCPViewSearchMode(t *testing.T) {
	manager, cfg := newMCPManager(t,
		map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
		},
		map[string][]string{"docs": {"search_code", "read_page"}},
	)
	settings := chat.MCPSettings{
		MaxTools: cfg.MCP.MaxTools,
		Servers: []chat.MCPServerSettings{
			{Name: "docs", Transport: "http", Target: cfg.MCP.Servers["docs"].URL, Enabled: true},
		},
		AlwaysPublic: []string{"mcp__docs__search_code", "mcp__docs__missing"},
	}
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	// 現在の MCP 一覧に存在する名前だけを数える。
	if view.AlwaysPublicTools != 1 {
		t.Errorf("AlwaysPublicTools = %d, want 1", view.AlwaysPublicTools)
	}

	// P1-5a: 件数表示の文言は Svelte が描くため、DTO の件数で固定する。
	section := mcpDTO(view)
	if section.AlwaysPublicTools != 1 || section.Counts.Published != 2 || section.Counts.Cached != 2 {
		t.Errorf("section = %+v, want 常時公開 1 / MCP検索対象 2 / キャッシュ 2", section)
	}
}

// TestNewMCPViewSearchModeTruncated は max_tools 打ち切りの文言を固定する（R-TS-16）。
func TestNewMCPViewSearchModeTruncated(t *testing.T) {
	defaults := config.Defaults(t.TempDir())
	cfg := &defaults
	cfg.MCP.MaxTools = 1
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	}
	cfg.MCP.TimeoutMS = 2000
	manager := newLoadedManager(t, cfg, map[string][]string{"docs": {"a", "b"}})
	settings := chat.MCPSettings{
		MaxTools: cfg.MCP.MaxTools,
		Servers:  []chat.MCPServerSettings{{Name: "docs", Transport: "http", Enabled: true}},
	}
	view := newMCPView(manager, settings, "", i18n.LocaleJA)
	if view.Counts.Dropped != 1 || view.Counts.Published != 1 {
		t.Fatalf("Counts = %+v, want dropped 1 / published 1", view.Counts)
	}
	// P1-5a: 打ち切り文言は Svelte が描くため、DTO の件数で固定する。
	section := mcpDTO(view)
	if section.Counts.Published != 1 || section.Counts.Cached != 2 || section.Counts.Dropped != 1 || section.MaxTools != 1 {
		t.Errorf("section = %+v, want MCP検索対象 1 / キャッシュ 2 / dropped 1 / max_tools 1", section)
	}
}
