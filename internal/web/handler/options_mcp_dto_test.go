package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/mcp"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsMCPDTO は optionsMCPPageView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsMCPDTO(t *testing.T) {
	t.Parallel()
	view := optionsMCPPageView{
		Notice: "保存しました",
		MCP: &optionsMCPView{
			Servers: []optionsMCPServerView{{
				Name:           "docs",
				Transport:      "http",
				Target:         "https://example.com/mcp",
				Enabled:        true,
				StateLabel:     "使用可能",
				StateBadge:     "badge-info",
				CachedTools:    2,
				PublishedTools: 1,
				Cached:         true,
				Stale:          true,
				LastError:      "失敗しました",
				PendingRestart: true,
				EnabledAction:  "/options/mcp/docs/enabled",
			}, {
				Name:          "local",
				Transport:     "stdio",
				Target:        "npx",
				Enabled:       false,
				StateLabel:    "使用済",
				StateBadge:    "badge-success",
				EnabledAction: "/options/mcp/local/enabled",
			}, {
				Name:          "broken",
				Transport:     "http",
				Target:        "http://127.0.0.1:1/mcp",
				Enabled:       true,
				StateLabel:    "失敗あり",
				StateBadge:    "badge-error",
				EnabledAction: "/options/mcp/broken/enabled",
			}, {
				Name:          "added",
				Transport:     "stdio",
				Target:        "node",
				Enabled:       true,
				StateLabel:    "未反映",
				StateBadge:    "badge-ghost",
				EnabledAction: "/options/mcp/added/enabled",
			}},
			Counts:            mcp.ToolCounts{Published: 3, Cached: 5, Dropped: 2},
			MaxTools:          10,
			ConfigChanged:     true,
			Error:             "致命的な失敗",
			LastRefresh:       &optionsMCPRefreshView{AtLabel: "2026-01-02 15:04:05", Lines: []string{"docs: 成功（1 件）"}},
			AlwaysPublicTools: 1,
		},
	}
	dto := newOptionsMCPDTO(view, "/base", "token-1")
	if dto.Notice != "保存しました" || dto.BasePath != "/base" || dto.CSRFToken != "token-1" {
		t.Errorf("DTO = %+v, want notice/base_path/csrf_token を保持", dto)
	}
	if dto.MCP == nil {
		t.Fatal("MCP が nil です")
	}
	if dto.MCP.Counts.Published != 3 || dto.MCP.Counts.Cached != 5 || dto.MCP.Counts.Dropped != 2 {
		t.Errorf("Counts = %+v, want published 3 / cached 5 / dropped 2", dto.MCP.Counts)
	}
	if dto.MCP.MaxTools != 10 || !dto.MCP.ConfigChanged || dto.MCP.Error != "致命的な失敗" || dto.MCP.AlwaysPublicTools != 1 {
		t.Errorf("section = %+v", dto.MCP)
	}
	if len(dto.MCP.Servers) != 4 {
		t.Fatalf("Servers = %d 件, want 4", len(dto.MCP.Servers))
	}
	wantTones := []string{"info", "success", "error", "ghost"}
	for i, want := range wantTones {
		if dto.MCP.Servers[i].StateTone != want {
			t.Errorf("Servers[%d].StateTone = %q, want %q", i, dto.MCP.Servers[i].StateTone, want)
		}
	}
	server := dto.MCP.Servers[0]
	if server.Name != "docs" || server.Transport != "http" || server.Target != "https://example.com/mcp" || !server.Enabled ||
		server.StateLabel != "使用可能" || server.CachedTools != 2 || server.PublishedTools != 1 || !server.Cached || !server.Stale ||
		server.LastError != "失敗しました" || !server.PendingRestart || server.EnabledAction != "/options/mcp/docs/enabled" {
		t.Errorf("Servers[0] = %+v", server)
	}
	if dto.MCP.LastRefresh == nil || dto.MCP.LastRefresh.AtLabel != "2026-01-02 15:04:05" || len(dto.MCP.LastRefresh.Lines) != 1 || dto.MCP.LastRefresh.Lines[0] != "docs: 成功（1 件）" {
		t.Errorf("LastRefresh = %+v", dto.MCP.LastRefresh)
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"notice":"保存しました"`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
		`"published":3`,
		`"cached":5`,
		`"dropped":2`,
		`"max_tools":10`,
		`"config_changed":true`,
		`"state_tone":"info"`,
		`"enabled_action":"/options/mcp/docs/enabled"`,
		`"always_public_tools":1`,
		`"at_label":"2026-01-02 15:04:05"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}

	// MCP が nil なら mcp: null になる。
	nilDTO := newOptionsMCPDTO(optionsMCPPageView{Notice: "保存しました"}, "", "token-1")
	if nilDTO.MCP != nil {
		t.Errorf("MCP = %+v, want nil", nilDTO.MCP)
	}
	raw, err = json.Marshal(nilDTO)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(raw), `"mcp":null`) {
		t.Errorf("DTO JSON に mcp:null がありません: %s", raw)
	}
}

// TestOptionsMCPShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsMCPShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsMCPDTO(optionsMCPPageView{
		Notice: "保存しました",
		MCP: &optionsMCPView{
			Error: "失敗</script>",
		},
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsMCP, optionsMCPPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-mcp-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-mcp.js",
		`\u003c/script\u003e`,
		"Freeman - MCP サーバの設定",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム・件数文言）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(html, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, "MCP検索対象") {
		t.Error("shell に件数文言が残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, "assets/options.js") {
		t.Error("shell に options.js が残っています（Svelte へ移したはず）")
	}
}
