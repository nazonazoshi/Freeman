package tool_test

import (
	"slices"
	"strings"
	"testing"

	"freeman/internal/tool"
)

// buildSearch はレジストリを組み立て、結果を返す。
func buildSearch(t *testing.T, in tool.BuildInput) *tool.BuildResult {
	t.Helper()
	built, err := tool.Build(in)
	if err != nil {
		t.Fatalf("Build が失敗しました: %v", err)
	}
	return built
}

// fixedTool は固定定義を 1 件作る。
func fixedTool(name, description, server, original string) tool.FixedTool {
	return tool.FixedTool{
		Definition: tool.Definition{
			Name:        name,
			Description: description,
			Parameters:  []byte(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		},
		Origin: tool.Origin{MCP: &tool.MCPOrigin{
			Server: server, Transport: "stdio", Tool: original,
		}},
	}
}

// TestBuildSearchPublishesFixedTools は登録順と公開集合を固定する（§13.3.4 / A-TS-1）。
func TestBuildSearchPublishesFixedTools(t *testing.T) {
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)
	beta := newFakeMCPTool("mcp__docs__beta", "docs", "Beta", `{"type":"object"}`)
	built := buildSearch(t, tool.BuildInput{
		MCP:          []tool.Tool{beta, alpha},
		AlwaysPublic: []string{"mcp__docs__alpha"},
	})

	// MCP は受け取った順、固定定義は最後。固定した名前は MCP 側から除く。
	wantNames := []string{
		"bash", "edit", "write", "tool_search", "tool_invoke",
		"mcp__docs__beta", "mcp__docs__alpha",
	}
	if got := built.Registry.Names(); !slices.Equal(got, wantNames) {
		t.Fatalf("Names() = %v, want %v", got, wantNames)
	}
	// 公開は 5 件 + always_public が登録順。
	wantPublic := []string{
		"bash", "edit", "write", "tool_search", "tool_invoke", "mcp__docs__alpha",
	}
	if got := definitionNames(built.Registry.Definitions()); !slices.Equal(got, wantPublic) {
		t.Fatalf("Definitions() = %v, want %v", got, wantPublic)
	}
	// All は固定定義も含む全登録。
	if got := definitionNames(built.Registry.All()); !slices.Equal(got, wantNames) {
		t.Fatalf("All() = %v, want %v", got, wantNames)
	}
}

// TestBuildSearchWithoutAlwaysPublic は公開が 5 件だけであることを確認する（A-TS-1）。
func TestBuildSearchWithoutAlwaysPublic(t *testing.T) {
	built := buildSearch(t, tool.BuildInput{
		MCP: []tool.Tool{newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)},
	})
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if got := definitionNames(built.Registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}
}

// TestBuildSearchResolvesAlwaysPublicFromMCP は名前・定義・Origin を写し取ることを確認する（R-TS-10）。
func TestBuildSearchResolvesAlwaysPublicFromMCP(t *testing.T) {
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)
	built := buildSearch(t, tool.BuildInput{
		MCP:          []tool.Tool{alpha},
		AlwaysPublic: []string{"mcp__docs__alpha"},
	})
	if len(built.Resolved) != 1 {
		t.Fatalf("Resolved = %+v, want 1 件", built.Resolved)
	}
	resolved := built.Resolved[0]
	if resolved.Definition.Name != "mcp__docs__alpha" || resolved.Definition.Description != "Alpha" {
		t.Errorf("Resolved の定義 = %+v", resolved.Definition)
	}
	if resolved.Origin.MCP == nil || resolved.Origin.MCP.Server != "docs" || resolved.Origin.MCP.Tool != "alpha" {
		t.Errorf("Resolved の Origin = %+v", resolved.Origin)
	}
}

// TestBuildSearchReportsMissingAlwaysPublic は一覧に無い名前を Missing に集めることを確認する。
func TestBuildSearchReportsMissingAlwaysPublic(t *testing.T) {
	built := buildSearch(t, tool.BuildInput{
		MCP:          []tool.Tool{newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)},
		AlwaysPublic: []string{"mcp__docs__alpha", "mcp__docs__missing"},
	})
	if want := []string{"mcp__docs__missing"}; !slices.Equal(built.Missing, want) {
		t.Fatalf("Missing = %v, want %v", built.Missing, want)
	}
	if len(built.Resolved) != 1 {
		t.Fatalf("Resolved = %+v, want 解決できた 1 件だけ", built.Resolved)
	}
	if got := definitionNames(built.Registry.Definitions()); slices.Contains(got, "mcp__docs__missing") {
		t.Fatalf("解決できない名前を公開しています: %v", got)
	}
}

// TestBuildSearchFixedDefinitionDoesNotChange は固定定義が生の MCP の定義に追随しないことを
// 確認する（D-TS-11 / A-TS-13）。
func TestBuildSearchFixedDefinitionDoesNotChange(t *testing.T) {
	live := newFakeMCPTool("mcp__docs__alpha", "docs", "変わった説明", `{"type":"object"}`)
	built := buildSearch(t, tool.BuildInput{
		MCP:   []tool.Tool{live},
		Fixed: []tool.FixedTool{fixedTool("mcp__docs__alpha", "固定した説明", "docs", "alpha")},
	})
	definitions := built.Registry.Definitions()
	if len(definitions) != 6 {
		t.Fatalf("Definitions() = %v, want 6 件", definitionNames(definitions))
	}
	if got := definitions[len(definitions)-1]; got.Description != "固定した説明" {
		t.Errorf("公開定義 = %q, want 固定した説明", got.Description)
	}
}

// TestBuildSearchFixedDelegatesToLiveTool は固定定義の実行が同名の MCP ツールへ委譲されることを
// 確認する。
func TestBuildSearchFixedDelegatesToLiveTool(t *testing.T) {
	live := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)
	live.outcome = tool.Outcome{Text: "live result"}
	built := buildSearch(t, tool.BuildInput{
		MCP:   []tool.Tool{live},
		Fixed: []tool.FixedTool{fixedTool("mcp__docs__alpha", "固定した説明", "docs", "alpha")},
	})

	result, err := built.Registry.Execute(t.Context(), "mcp__docs__alpha", `{"q":"x"}`, tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if result.Text != "live result" || result.Failed {
		t.Fatalf("結果 = %+v, want 委譲先の結果", result)
	}
	if string(live.lastArgs) != `{"q":"x"}` {
		t.Errorf("委譲先の引数 = %s", live.lastArgs)
	}
}

// TestBuildSearchFixedInvokeOnly は invoke-only な固定公開が直接実行できないことを確認する。
func TestBuildSearchFixedInvokeOnly(t *testing.T) {
	live := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)
	live.outcome = tool.Outcome{Text: "live result"}
	built := buildSearch(t, tool.BuildInput{
		MCP:          []tool.Tool{live},
		AlwaysPublic: []string{"mcp__docs__alpha"},
		InvokeOnly:   []string{"mcp__docs__alpha"},
	})

	direct, err := built.Registry.Execute(t.Context(), "mcp__docs__alpha", `{"q":"x"}`, tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !direct.Failed || !strings.Contains(direct.Text, "must be invoked via tool_invoke") {
		t.Fatalf("直接実行 = %+v, want invoke-only の拒否", direct)
	}
	if len(live.lastArgs) != 0 {
		t.Fatalf("直接実行で委譲先が呼ばれました: %s", live.lastArgs)
	}

	// always_public は公開済みなので tool_invoke の対象にもならない（R-TS-6a）。
	viaInvoke, err := built.Registry.Execute(t.Context(), "tool_invoke",
		`{"name":"mcp__docs__alpha","arguments":{"q":"x"}}`, tool.ExecContext{})
	if err != nil {
		t.Fatalf("tool_invoke が失敗しました: %v", err)
	}
	if !viaInvoke.Failed || !strings.Contains(viaInvoke.Text, "cannot be invoked via tool_invoke") {
		t.Fatalf("tool_invoke 経由 = %+v, want 公開済みの拒否", viaInvoke)
	}
}

// TestBuildSearchFixedWithoutLiveTool は委譲先が無いときの ERROR を確認する（D-TS-11）。
func TestBuildSearchFixedWithoutLiveTool(t *testing.T) {
	built := buildSearch(t, tool.BuildInput{
		Fixed: []tool.FixedTool{fixedTool("mcp__docs__alpha", "固定した説明", "docs", "alpha")},
	})
	if got := definitionNames(built.Registry.Definitions()); !slices.Contains(got, "mcp__docs__alpha") {
		t.Fatalf("固定定義が公開されていません: %v", got)
	}
	result, err := built.Registry.Execute(t.Context(), "mcp__docs__alpha", `{}`, tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !result.Failed || !strings.Contains(result.Text, `mcp server "docs" is not connected`) {
		t.Fatalf("結果 = %+v, want ERROR: mcp server \"docs\" is not connected", result)
	}
}

// TestBuildSearchFixedToolIsNotSearchable は固定定義が検索索引に入らないことを確認する
// （検索対象は MCP の生の一覧だけ）。
func TestBuildSearchFixedToolIsNotSearchable(t *testing.T) {
	built := buildSearch(t, tool.BuildInput{
		Fixed: []tool.FixedTool{fixedTool("mcp__docs__alpha", "Alpha", "docs", "alpha")},
	})
	result, err := built.Registry.Execute(t.Context(), "tool_search", `{"query":"alpha"}`, tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !result.Failed {
		t.Fatalf("固定定義だけの索引で検索が成功しました: %+v", result)
	}
}

// TestBuildSearchResolvedFixedSkipsResolution は解決済みフラグがあるとき再解決しないことを
// 確認する（P2-4）。
func TestBuildSearchResolvedFixedSkipsResolution(t *testing.T) {
	built := buildSearch(t, tool.BuildInput{
		MCP:           []tool.Tool{newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha", `{"type":"object"}`)},
		AlwaysPublic:  []string{"mcp__docs__alpha"},
		FixedResolved: true,
	})
	if len(built.Missing) != 0 {
		t.Fatalf("Missing = %v, want 空（解決済みなら警告しない）", built.Missing)
	}
	if len(built.Resolved) != 0 {
		t.Fatalf("Resolved = %+v, want 空（Fixed が空のまま確定）", built.Resolved)
	}
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if got := definitionNames(built.Registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}
}
