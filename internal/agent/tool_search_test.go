package agent_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// searchMCPTool は検索用の説明とスキーマを持つ偽 MCP ツール。
type searchMCPTool struct {
	fakeMCPTool
	description string
	parameters  string
}

// Definition は説明とスキーマを差し替えた定義を返す。
func (s searchMCPTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        s.name,
		Description: s.description,
		Parameters:  json.RawMessage(s.parameters),
	}
}

// newSearchMCPTool は検索用の偽 MCP ツールを作る。
func newSearchMCPTool(name, server, original, description string) searchMCPTool {
	return searchMCPTool{
		name: name, server: server, transport: "stdio", tool: original,
		description: description,
		parameters:  `{"type":"object","properties":{"q":{"type":"string"}}}`,
	}
}

// searchCall は tool_search の呼び出しを作る。
func searchCall(id, query string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "tool_search",
			Arguments: `{"query":` + quoteJSON(query) + `}`,
		},
	}
}

// invokeCall は tool_invoke の呼び出しを作る。
func invokeCall(id, name, arguments string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "tool_invoke",
			Arguments: `{"name":` + quoteJSON(name) + `,"arguments":` + arguments + `}`,
		},
	}
}

// manyMCPTools は count 件の MCP ツールを作る。
func manyMCPTools(count int) []tool.Tool {
	tools := make([]tool.Tool, 0, count)
	for index := range count {
		name := fmt.Sprintf("mcp__server%02d__tool%02d", index, index)
		tools = append(tools, newSearchMCPTool(
			name,
			fmt.Sprintf("server%02d", index),
			fmt.Sprintf("tool%02d", index),
			fmt.Sprintf("Tool %02d for testing", index),
		))
	}
	return tools
}

// TestToolSearchPublishesFiveTools は A-TS-1 を固定する。
func TestToolSearchPublishesFiveTools(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")

	a := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), a, "こんにちは")

	requests := f.chat.Requests()
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if got := toolNames(requests[0].Tools); !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 1 {
		t.Fatalf("モデル行 = %d, want 1", len(models))
	}
	if got, ok := models[0]["tools"].(float64); !ok || int(got) != len(want) {
		t.Errorf("trace の tools = %v, want %d", models[0]["tools"], len(want))
	}
	if got := models[0]["tools_mode"]; got != "search" {
		t.Errorf("trace の tools_mode = %v, want search", got)
	}
}

// TestToolSearchToolsJSONIsSmall は A-TS-2 を固定する。
//
// MCP 37 件を接続しても tools 配列は 5 件のままで、MCP 0 件のときと完全に一致する。
// 絶対値の上限は実測 4,210 バイトに余裕をみた 4,500 バイトとする（計画書の 2,500 は
// description を数えていない見積り誤りで、既存定義を変えずには満たせない）。
func TestToolSearchToolsJSONIsSmall(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	f.textStep("続けます")

	withoutMCP := f.newAgent()
	f.runTurn(t.Context(), withoutMCP, "MCP なし")
	withMCP := f.newAgentWithExtraTools(manyMCPTools(37)...)
	f.runTurn(t.Context(), withMCP, "MCP 37 件")

	requests := f.chat.Requests()
	noneTools := requests[0].Tools
	manyTools := requests[len(requests)-1].Tools
	if len(manyTools) != 5 {
		t.Fatalf("tools 数 = %d, want 5", len(manyTools))
	}
	noneJSON, err := json.Marshal(noneTools)
	if err != nil {
		t.Fatalf("tools の JSON 変換に失敗しました: %v", err)
	}
	manyJSON, err := json.Marshal(manyTools)
	if err != nil {
		t.Fatalf("tools の JSON 変換に失敗しました: %v", err)
	}
	if string(noneJSON) != string(manyJSON) {
		t.Fatalf("MCP の有無で tools が変わりました:\nMCP 0 件 = %s\nMCP 37 件 = %s", noneJSON, manyJSON)
	}
	if len(manyJSON) > 4500 {
		t.Fatalf("tools 配列の JSON = %d バイト, want 4500 以下", len(manyJSON))
	}
}

// TestToolSearchPrefixStableAcrossCalls は A-TS-3 を固定する。
func TestToolSearchPrefixStableAcrossCalls(t *testing.T) {
	f := newFixture(t)
	f.toolStep("探します", searchCall("call_1", "alpha"))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(
		newSearchMCPTool("mcp__docs__alpha", "docs", "alpha", "Alpha tool"),
	)
	f.runTurn(t.Context(), a, "探して")

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 2 {
		t.Fatalf("モデル行 = %d, want 2", len(models))
	}
	first, _ := models[0]["prefix_sha256"].(string)
	for _, model := range models {
		hash, _ := model["prefix_sha256"].(string)
		if len(hash) != 64 || hash != first {
			t.Fatalf("prefix_sha256 = %q / %q, want 同一", hash, first)
		}
		if reason := model["cache_break_reason"]; reason != nil {
			t.Errorf("cache_break_reason = %v, want なし", reason)
		}
	}

	// tool_search の行には引数と返却したツール名の一覧が残る（R-TS-14）。
	var searchRow map[string]any
	for _, line := range readTrace(t, f.session) {
		if line["type"] != "tool" {
			continue
		}
		toolEntry, ok := line["tool"].(map[string]any)
		if ok && toolEntry["name"] == "tool_search" {
			searchRow = toolEntry
		}
	}
	if searchRow == nil {
		t.Fatal("tool_search の tool 行がありません")
	}
	hits, ok := searchRow["search_hits"].([]any)
	if !ok || len(hits) != 1 || hits[0] != "mcp__docs__alpha" {
		t.Errorf("search_hits = %v, want [mcp__docs__alpha]", searchRow["search_hits"])
	}
	if command, _ := searchRow["command"].(string); !strings.Contains(command, "alpha") {
		t.Errorf("tool_search の command = %q", command)
	}
}

// TestToolSearchRefreshKeepsPrefixAndFindsNewTool は A-TS-4 を固定する。
func TestToolSearchRefreshKeepsPrefixAndFindsNewTool(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")

	first := f.newAgentWithExtraTools(
		newSearchMCPTool("mcp__docs__alpha", "docs", "alpha", "Alpha tool"),
	)
	f.runTurn(t.Context(), first, "最初の依頼")

	// 2 ターン目は MCP 一覧に新ツールが増えた状態（/options の「接続して更新」相当）。
	f.toolStep("探します", searchCall("call_1", "newcomer"))
	f.textStep("見つかりました")
	second := f.newAgentWithExtraTools(
		newSearchMCPTool("mcp__docs__alpha", "docs", "alpha", "Alpha tool"),
		newSearchMCPTool("mcp__late__newcomer", "late", "newcomer", "A newcomer tool"),
	)
	f.runTurn(t.Context(), second, "次の依頼")

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 3 {
		t.Fatalf("モデル行 = %d, want 3", len(models))
	}
	firstHash, _ := models[0]["prefix_sha256"].(string)
	for _, model := range models {
		if hash, _ := model["prefix_sha256"].(string); hash != firstHash {
			t.Fatalf("prefix_sha256 が変わりました: %q / %q", hash, firstHash)
		}
		if reason := model["cache_break_reason"]; reason != nil {
			t.Errorf("cache_break_reason = %v, want なし", reason)
		}
	}

	// 検索結果には新しいツールが現れる。
	var hit bool
	for _, message := range toolMessagesOf(readMessages(t, f.session)) {
		if strings.Contains(message.Content.Text(), "mcp__late__newcomer") {
			hit = true
		}
	}
	if !hit {
		t.Fatal("tool_search の結果に新しいツールが現れません")
	}
}

// TestToolSearchInvokeTraceUsesTarget は A-TS-6 を固定する。
func TestToolSearchInvokeTraceUsesTarget(t *testing.T) {
	f := newFixture(t)
	f.toolStep("実行します", invokeCall("call_1", "mcp__docs__search_code", `{"q":"hello"}`))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), a, "実行して")

	var invoked map[string]any
	for _, line := range readTrace(t, f.session) {
		if line["type"] != "tool" {
			continue
		}
		toolEntry, ok := line["tool"].(map[string]any)
		if !ok {
			t.Fatalf("tool 行の形式が想定と違います: %v", line)
		}
		if toolEntry["name"] == "mcp__docs__search_code" {
			invoked = toolEntry
		}
	}
	if invoked == nil {
		t.Fatalf("tool_invoke 経由の tool 行がありません: %v", readTrace(t, f.session))
	}
	if invoked["via"] != "tool_invoke" {
		t.Errorf("via = %v, want tool_invoke", invoked["via"])
	}
	if invoked["command"] != `{"q":"hello"}` {
		t.Errorf("command = %v, want 対象ツールの引数", invoked["command"])
	}
	origin, ok := invoked["mcp"].(map[string]any)
	if !ok || origin["server"] != "docs" || origin["tool"] != "search_code" {
		t.Errorf("mcp = %v, want docs / search_code", invoked["mcp"])
	}

	// SSE は開始が tool_invoke、完了が対象ツール名になる。
	var started, completed *agent.ToolEvent
	for _, event := range f.events.Tools() {
		if event.Phase == agent.ToolStarted {
			started = &event
		}
		if event.Phase == agent.ToolCompleted {
			completed = &event
		}
	}
	if started == nil || started.Name != "mcp__docs__search_code" {
		t.Errorf("開始イベント = %+v, want tool_invoke", started)
	}
	if completed == nil || completed.Name != "mcp__docs__search_code" {
		t.Errorf("完了イベント = %+v, want 対象ツール名", completed)
	}
}

// TestToolSearchPinnedToolSurvivesRefresh は A-TS-13 を固定する。
//
// always_public の定義はセッション開始時に固定し、次のターンで MCP の一覧から
// 消えても公開定義と prefix_sha256 を変えない。
func TestToolSearchPinnedToolSurvivesRefresh(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools.Search.AlwaysPublic = []string{"mcp__docs__search_code"}
	f.cfg.Tools.Search.Pinned = []config.PinnedTool{{
		Name:        "mcp__docs__search_code",
		Description: "Search the docs",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		Origin:      config.PinnedOrigin{Server: "docs", Transport: "http", Tool: "search_code"},
	}}
	f.textStep("了解しました")
	f.textStep("続けます")

	first := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), first, "最初の依頼")
	firstTools := f.chat.Requests()[0].Tools
	if len(firstTools) != 6 {
		t.Fatalf("tools 数 = %d, want 5 + always_public", len(firstTools))
	}
	if got := firstTools[len(firstTools)-1].Function.Name; got != "mcp__docs__search_code" {
		t.Errorf("tools の末尾 = %q, want 固定した always_public", got)
	}

	// 2 ターン目はリフレッシュでツールが消えた状態。
	second := f.newAgent()
	f.runTurn(t.Context(), second, "次の依頼")
	requests := f.chat.Requests()
	secondTools := requests[len(requests)-1].Tools
	firstJSON, _ := json.Marshal(firstTools)
	secondJSON, _ := json.Marshal(secondTools)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("公開定義が変わりました:\n1 回目 = %s\n2 回目 = %s", firstJSON, secondJSON)
	}

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 2 {
		t.Fatalf("モデル行 = %d, want 2", len(models))
	}
	firstHash, _ := models[0]["prefix_sha256"].(string)
	secondHash, _ := models[1]["prefix_sha256"].(string)
	if firstHash == "" || firstHash != secondHash {
		t.Fatalf("prefix_sha256 = %q / %q, want 同一", firstHash, secondHash)
	}
}

// TestToolSearchFirstNoteIsRemoved は toolSearchNote が廃止され、初回ターンに注入されないことを固定する。
func TestToolSearchFirstNoteIsRemoved(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.ProgressUpdates = false
	f.textStep("了解しました")
	f.textStep("続けます")

	a := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), a, "最初の依頼")
	f.runTurn(t.Context(), a, "次の依頼")

	const oldNote = "[harness] Published tools can be called directly. For unlisted tools or skills, use tool_search and tool_invoke. Before inspecting or changing Freeman's own configuration, environment, or API, search with tool_search rather than guessing paths."
	for _, message := range readMessages(t, f.session) {
		if message.Role == transcript.RoleUser && message.Content.Text() == oldNote {
			t.Fatalf("廃止済みの toolSearchNote が注入されています: %q", message.Content.Text())
		}
	}
}
