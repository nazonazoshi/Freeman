package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/shell"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// fakeMCPTool は MCP の実装を知らない agent でもツールを登録できることを示すテスト用ツール。
type fakeMCPTool struct {
	name string
	// server / transport / tool はトレースに載せる由来（§12.8）。
	server    string
	transport string
	tool      string
}

// Definition はツール定義を返す。
func (f fakeMCPTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        f.name,
		Description: "テスト用の MCP ツール",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

// Execute は固定の本文を返す。
func (f fakeMCPTool) Execute(context.Context, json.RawMessage, tool.ExecContext) (tool.Outcome, error) {
	return tool.Outcome{Text: "mcp ok"}, nil
}

// Origin はトレースに載せる由来を返す。
func (f fakeMCPTool) Origin() tool.Origin {
	return tool.Origin{MCP: &tool.MCPOrigin{
		Server:    f.server,
		Transport: f.transport,
		Tool:      f.tool,
	}}
}

// mcpTool はテストで使う MCP ツールを作る。
func mcpTool() fakeMCPTool {
	return fakeMCPTool{name: "mcp__docs__search_code", server: "docs", transport: "http", tool: "search_code"}
}

// mcpCall は MCP ツール呼び出しを作る。
func mcpCall(id string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "mcp__docs__search_code",
			Arguments: `{"q":"hello"}`,
		},
	}
}

// TestAgentRegistersExtraToolsAfterBuiltins は並びと実行を固定する（R-MCP-5 / A39 の前半）。
// MCP は検索索引にだけ入り、always_public に指定したものだけが固定定義として末尾に載る。
func TestAgentRegistersExtraToolsAfterBuiltins(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools.Search.AlwaysPublic = []string{"mcp__docs__search_code"}
	f.toolStep("検索します", mcpCall("call_1"))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), a, "検索して")

	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("モデル呼び出しがありません")
	}
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke", "mcp__docs__search_code"}
	if got := toolNames(requests[0].Tools); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツールの並び = %v, want %v", got, want)
	}

	// 結果は既存経路（tool メッセージ）でモデルへ返る。
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 {
		t.Fatalf("ツール結果数 = %d, want 1", len(results))
	}
	if !strings.Contains(results[0].Content.Text(), "mcp ok") {
		t.Errorf("ツール結果 = %q, want 本文 mcp ok", results[0].Content.Text())
	}
}

// TestAgentWithoutExtraToolsHasOnlyBuiltins は mcp 未設定時の公開集合を固定する（R-MCP-1）。
func TestAgentWithoutExtraToolsHasOnlyBuiltins(t *testing.T) {
	f := newFixture(t)
	f.textStep("完了しました")

	a := f.newAgent()
	f.runTurn(t.Context(), a, "こんにちは")

	requests := f.chat.Requests()
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if got := toolNames(requests[0].Tools); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツールの並び = %v, want %v", got, want)
	}
}

// TestTraceRecordsMCPOrigin は trace の mcp フィールドを固定する（§12.8）。
func TestTraceRecordsMCPOrigin(t *testing.T) {
	f := newFixture(t)
	f.toolStep("実行します", toolCall("call_1", "echo hi"), mcpCall("call_2"))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(mcpTool())
	f.runTurn(t.Context(), a, "実行して")

	raw, err := os.ReadFile(filepath.Join(f.session.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("trace.jsonl を読めませんでした: %v", err)
	}
	var sawBuiltin, sawMCP bool
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("トレース行の解析に失敗しました: %v\n%s", err, line)
		}
		if entry["type"] != "tool" {
			continue
		}
		toolEntry, ok := entry["tool"].(map[string]any)
		if !ok {
			t.Fatalf("tool 行の形式が想定と違います: %s", line)
		}
		name, _ := toolEntry["name"].(string)
		mcp, hasMCP := toolEntry["mcp"]
		switch name {
		case "bash":
			sawBuiltin = true
			if hasMCP {
				t.Errorf("組み込みツールの行に mcp があります: %s", line)
			}
		case "mcp__docs__search_code":
			sawMCP = true
			origin, ok := mcp.(map[string]any)
			if !ok {
				t.Fatalf("mcp フィールドの形式が想定と違います: %s", line)
			}
			if origin["server"] != "docs" || origin["transport"] != "http" || origin["tool"] != "search_code" {
				t.Errorf("mcp = %v, want docs / http / search_code", origin)
			}
		}
	}
	if !sawBuiltin || !sawMCP {
		t.Fatalf("トレースにツール行が揃っていません: builtin=%v mcp=%v\n%s", sawBuiltin, sawMCP, raw)
	}
}

// blockingMCPTool は ctx のキャンセルまで待つテスト用の MCP ツール。
type blockingMCPTool struct {
	fakeMCPTool
}

// Execute は停止操作まで待ち、既存の中断経路に乗ることを確かめられるようにする。
func (b blockingMCPTool) Execute(ctx context.Context, _ json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	<-ctx.Done()
	return tool.Outcome{Text: "ERROR: " + ctx.Err().Error(), Failed: true}, nil
}

// TestRunTurnInterruptCompletesMCPToolCall は MCP ツールも既存の中断経路に乗ることを固定する（R-AGT-3 / A44）。
func TestRunTurnInterruptCompletesMCPToolCall(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", mcpCall("call_1"))

	a := f.newAgentWithExtraTools(blockingMCPTool{fakeMCPTool: mcpTool()})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	outcome := f.runTurn(ctx, a, "停止の確認")

	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "利用者が停止しました") {
		t.Errorf("Error = %q", outcome.Error)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 {
		t.Fatalf("ツール結果数 = %d, want 1", len(results))
	}
	if results[0].Content.Text() != session.InterruptedToolResult {
		t.Errorf("ツール結果 = %q, want %q", results[0].Content.Text(), session.InterruptedToolResult)
	}
}

// failingMCPTool は ERROR: を返すテスト用の MCP ツール。
type failingMCPTool struct {
	fakeMCPTool
}

// Execute は失敗の結果を返す（Go のエラーにはしない）。
func (f failingMCPTool) Execute(context.Context, json.RawMessage, tool.ExecContext) (tool.Outcome, error) {
	return tool.Outcome{Text: "ERROR: mcp server unavailable", Failed: true}, nil
}

// TestRunTurnContinuesAfterMCPToolFailure は MCP ツールの失敗でターンが止まらないことを固定する（A41 の後半）。
func TestRunTurnContinuesAfterMCPToolFailure(t *testing.T) {
	f := newFixture(t)
	f.toolStep("呼び出します", mcpCall("call_1"))
	f.textStep("失敗しましたが続けます")

	a := f.newAgentWithExtraTools(failingMCPTool{fakeMCPTool: mcpTool()})
	outcome := f.runTurn(t.Context(), a, "実行して")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 || !strings.HasPrefix(results[0].Content.Text(), "ERROR: ") {
		t.Fatalf("ツール結果 = %+v, want ERROR: 接頭辞", results)
	}
}

// TestAgentToolsGoldenWithoutMCP は mcp 未設定時の tools 配列を固定する（R-MCP-1）。
//
// 既定ツール（bash / edit / write / tool_search / tool_invoke）の定義と完全一致し、
// MCP ツールが混ざらないことを確かめる。
func TestAgentToolsGoldenWithoutMCP(t *testing.T) {
	f := newFixture(t)
	f.textStep("完了しました")

	a := f.newAgent()
	f.runTurn(t.Context(), a, "こんにちは")

	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("モデル呼び出しがありません")
	}
	got := requests[0].Tools
	want := []tool.Tool{
		tool.NewBash(time.Duration(f.cfg.Agent.BashTimeoutSec)*time.Second, shell.Spec{}),
		tool.NewEdit(),
		tool.NewWrite(),
		tool.NewSearch(nil, tool.SearchOptions{}),
		tool.NewInvoke(nil),
	}
	if len(got) != len(want) {
		t.Fatalf("tools 数 = %d, want %d（MCP 未設定時もメタ 2 を含む）", len(got), len(want))
	}
	for i, item := range want {
		definition := item.Definition()
		converted := got[i]
		if converted.Type != "function" {
			t.Errorf("%s の type = %q, want function", definition.Name, converted.Type)
		}
		if converted.Function.Name != definition.Name {
			t.Errorf("tools[%d].name = %q, want %q", i, converted.Function.Name, definition.Name)
		}
		if converted.Function.Description != definition.Description {
			t.Errorf("%s の description が変わりました", definition.Name)
		}
		if string(converted.Function.Parameters) != string(definition.Parameters) {
			t.Errorf("%s の parameters が変わりました: %s", definition.Name, converted.Function.Parameters)
		}
	}
}

// TestMCPToolsKeepPrefixHashStable は MCP ツールを足しても再起動相当で
// tools 配列と prefix_sha256 が変わらないことを固定する（A46）。
func TestMCPToolsKeepPrefixHashStable(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	f.textStep("続けます")

	// 1 回目（起動時）。
	first := f.newAgentWithExtraTools(mcpTool())
	if outcome := f.runTurn(t.Context(), first, "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("1 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	firstTools := f.chat.Requests()[0].Tools

	// 2 回目（同じ設定・同じキャッシュでの再起動相当）。
	second := f.newAgentWithExtraTools(mcpTool())
	if outcome := f.runTurn(t.Context(), second, "次の依頼"); outcome.Status != "replied" {
		t.Fatalf("2 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	requests := f.chat.Requests()
	secondTools := requests[len(requests)-1].Tools
	if !reflect.DeepEqual(firstTools, secondTools) {
		t.Fatalf("tools 配列が変わりました:\n1 回目 = %+v\n2 回目 = %+v", firstTools, secondTools)
	}

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 2 {
		t.Fatalf("モデル呼び出しのトレース = %d 行, want 2", len(models))
	}
	firstHash, _ := models[0]["prefix_sha256"].(string)
	secondHash, _ := models[1]["prefix_sha256"].(string)
	if len(firstHash) != 64 {
		t.Fatalf("prefix_sha256 が SHA-256 ではありません: %q", firstHash)
	}
	if firstHash != secondHash {
		t.Errorf("prefix_sha256 = %q（1 回目）/ %q（2 回目）, want 同一", firstHash, secondHash)
	}
}
