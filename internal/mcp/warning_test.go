package mcp

import (
	"strings"
	"testing"

	"freeman/internal/config"
)

// TestMaxToolsWarningWording は max_tools 打ち切りの警告文言を固定する（R-TS-16）。
func TestMaxToolsWarningWording(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	cfg.MCP.MaxTools = 1
	writeTestCache(t, cfg, map[string]cacheServer{
		"docs": cachedServer(cfg, "docs", "b", "a"),
	})
	logger, buffer := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)

	if counts := manager.ToolCounts(); counts.Published != 1 || counts.Dropped != 1 {
		t.Fatalf("ToolCounts = %+v, want published 1 / dropped 1", counts)
	}
	want := "残りは検索対象から外れます"
	if got := buffer.String(); !strings.Contains(got, want) {
		t.Errorf("警告ログに %q がありません:\n%s", want, got)
	}
}
