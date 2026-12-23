package mcp

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/config"
	"freeman/internal/shell"
	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// newAdapter は httptest の MCP サーバ 1 台分のアダプタを作る。
func newAdapter(t *testing.T, cfg *config.Config) (tool.Tool, *Manager) {
	t.Helper()
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	tools := manager.Tools()
	if len(tools) != 1 {
		t.Fatalf("ツール数 = %d, want 1", len(tools))
	}
	return tools[0], manager
}

// TestAdapterCallsToolAndReusesSession は A39 / A47 の前半を固定する。
func TestAdapterCallsToolAndReusesSession(t *testing.T) {
	counter := &methodCounter{}
	server := newContentTestServer(t, counter, &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "検索結果"}},
	})
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	if want := "mcp__docs__search_code"; item.Definition().Name != want {
		t.Fatalf("Definition().Name = %q, want %q", item.Definition().Name, want)
	}
	provider, ok := item.(tool.OriginProvider)
	if !ok {
		t.Fatal("MCP ツールが提供元を返していません")
	}
	origin := provider.Origin()
	if origin.MCP == nil || origin.MCP.Server != "docs" || origin.MCP.Transport != "http" || origin.MCP.Tool != "search_code" {
		t.Fatalf("Origin = %+v, want docs / http / search_code", origin.MCP)
	}

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{"q":"hello"}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if outcome.Text != "検索結果" || outcome.Failed {
		t.Fatalf("Outcome = %+v, want 本文 検索結果", outcome)
	}

	// 2 回目の呼び出しでは再接続・再 initialize をしない（A47）。
	before := counter.snapshot()
	if _, err := item.Execute(t.Context(), json.RawMessage(`{"q":"again"}`), tool.ExecContext{}); err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	after := counter.snapshot()
	if after["tools/call"] != before["tools/call"]+1 {
		t.Errorf("tools/call の増分 = %d, want 1", after["tools/call"]-before["tools/call"])
	}
	for _, method := range []string{"initialize", "discover"} {
		if after[method] != before[method] {
			t.Errorf("2 回目で %s が %d 回増えました（再接続）", method, after[method]-before[method])
		}
	}
}

// TestAdapterReturnsToolError は isError の結果を ERROR: で返すことを固定する（R-MCP-3）。
func TestAdapterReturnsToolError(t *testing.T) {
	server := newContentTestServer(t, nil, &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "見つかりません"}},
		IsError: true,
	})
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || outcome.Text != "ERROR: 見つかりません" {
		t.Fatalf("Outcome = %+v, want ERROR: 見つかりません", outcome)
	}
}

// TestAdapterRejectsInvalidArguments は JSON オブジェクト以外を実行しないことを固定する（§12.6）。
func TestAdapterRejectsInvalidArguments(t *testing.T) {
	counter := &methodCounter{}
	server := newContentTestServer(t, counter, &sdkmcp.CallToolResult{})
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	for _, args := range []string{`[]`, `"text"`, `1`, `null`, `{`} {
		outcome, err := item.Execute(t.Context(), json.RawMessage(args), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		want := "ERROR: mcp__docs__search_code: arguments は JSON オブジェクトである必要があります"
		if outcome.Text != want || !outcome.Failed {
			t.Errorf("args=%s の Outcome = %+v, want %q", args, outcome, want)
		}
	}
	// 実行していないのでサーバへは接続しない。
	if counts := counter.snapshot(); len(counts) != 0 {
		t.Errorf("引数エラーでサーバへ接続しました: %v", counts)
	}
}

// TestAdapterNotConnected は接続できないサーバの呼び出しを固定する（R-MCP-3）。
func TestAdapterNotConnected(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"broken": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"broken": cachedServer(cfg, "broken", "search_code")})
	item, _ := newAdapter(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	want := `ERROR: mcp server "broken" is not connected`
	if outcome.Text != want || !outcome.Failed {
		t.Fatalf("Outcome = %+v, want %q", outcome, want)
	}
}

// TestAdapterAppliesCallTimeout は call_timeout_ms で打ち切ることを固定する（§12.7）。
func TestAdapterAppliesCallTimeout(t *testing.T) {
	server := newSlowTestServer(t, nil)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL, CallTimeoutMS: 100},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	started := time.Now()
	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("call_timeout_ms が効いていません: %s", elapsed)
	}
}

// TestAdapterOutputIsTruncatedByRegistry は A43 の経路を固定する。
//
// 切り詰めと全文保存は tool.Registry.Execute が担う（MCP 側では行わない）。
func TestAdapterOutputIsTruncatedByRegistry(t *testing.T) {
	full := strings.Repeat("長い出力です。", 50)
	server := newContentTestServer(t, nil, &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: full}},
	})
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	registry, err := tool.NewRegistry(item)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	execCtx := tool.ExecContext{SessionDir: t.TempDir(), Turn: 1, Seq: 1, OutputMaxChars: 40}
	result, err := registry.Execute(t.Context(), item.Definition().Name, `{}`, execCtx)
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !result.Truncated {
		t.Fatalf("Truncated = false, want true: %+v", result)
	}
	if result.FullOutputPath == "" {
		t.Fatal("全文の保存先がありません")
	}
	saved, err := os.ReadFile(result.FullOutputPath)
	if err != nil {
		t.Fatalf("全文の読み込みに失敗しました: %v", err)
	}
	if string(saved) != full {
		t.Error("全文が保存されていません")
	}
}

// TestRegistryIncludesMCPToolsInOrder はツール定義の並びを固定する（R-MCP-5）。
func TestRegistryIncludesMCPToolsInOrder(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"zeta":  {Transport: "http", URL: "http://127.0.0.1:1/mcp", ToolPrefix: "zeta"},
		"alpha": {Transport: "http", URL: "http://127.0.0.1:1/mcp", ToolPrefix: "alpha"},
	})
	writeTestCache(t, cfg, map[string]cacheServer{
		"zeta":  cachedServer(cfg, "zeta", "b", "a"),
		"alpha": cachedServer(cfg, "alpha", "run"),
	})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	items := []tool.Tool{tool.NewBash(time.Second, shell.Spec{}), tool.NewEdit(), tool.NewWrite()}
	items = append(items, manager.Tools()...)
	registry, err := tool.NewRegistry(items...)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	want := []string{
		"bash", "edit", "write",
		"mcp__alpha__run", "mcp__zeta__a", "mcp__zeta__b",
	}
	if got := registry.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツールの並び = %v, want %v", got, want)
	}
	// MCP ツールだけが提供元を持つ。
	if origin := registry.Origin("bash"); origin.MCP != nil {
		t.Errorf("bash が提供元を持っています: %+v", origin)
	}
	if origin := registry.Origin("mcp__zeta__a"); origin.MCP == nil || origin.MCP.Tool != "a" {
		t.Errorf("mcp__zeta__a の提供元 = %+v", origin)
	}
}

// TestToolsWithoutCache は mcp 未設定・キャッシュ無しならツール 0 件を固定する（R-MCP-1）。
func TestToolsWithoutCache(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if tools := manager.Tools(); len(tools) != 0 {
		t.Fatalf("ツール数 = %d, want 0（キャッシュ無し）", len(tools))
	}
	if tools := New(testConfig(t, nil), discardLogger()); tools.Tools() != nil {
		t.Error("mcp 未設定なのにツールがあります")
	}
}

// TestAdapterCancelsCall は ctx のキャンセルで tools/call を打ち切ることを固定する（§12.7 / A44）。
//
// キャンセルは SDK が notifications/cancelled としてサーバへ伝えるため、
// サーバ側のハンドラも ctx の終了で戻る。
func TestAdapterCancelsCall(t *testing.T) {
	counter := &methodCounter{}
	server := newSlowTestServer(t, counter)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, _ := newAdapter(t, cfg)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := time.Now()
	done := make(chan tool.Outcome, 1)
	go func() {
		outcome, err := item.Execute(ctx, json.RawMessage(`{}`), tool.ExecContext{})
		if err != nil {
			t.Errorf("Execute が失敗しました: %v", err)
		}
		done <- outcome
	}()
	// tools/call がサーバへ届いてからキャンセルする（固定 sleep では待たない）。
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		return counter.snapshot()["tools/call"] > 0
	}) {
		t.Fatal("tools/call がサーバへ届きませんでした")
	}
	cancel()

	var outcome tool.Outcome
	select {
	case outcome = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("キャンセルで止まっていません")
	}
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("キャンセルで止まっていません: %s", elapsed)
	}
	// SDK が notifications/cancelled を送る（§12.7）。送信は非同期なので期限付きで待つ。
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		return counter.snapshot()["notifications/cancelled"] > 0
	}) {
		t.Fatal("notifications/cancelled が送られていません")
	}
}

// TestAdapterCallsStdioTool は stdio サーバのツール呼び出しを固定する（A39 の stdio 経路）。
func TestAdapterCallsStdioTool(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {Transport: "stdio", Command: os.Args[0], Env: map[string]string{helperEnv: "1"}},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, _ := newAdapter(t, cfg)

	if want := "mcp__helper__echo"; item.Definition().Name != want {
		t.Fatalf("Definition().Name = %q, want %q", item.Definition().Name, want)
	}
	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	// ヘルパーのツールは内容を返さない。
	if want := "OK: mcp__helper__echo (no content)"; outcome.Text != want {
		t.Fatalf("Text = %q, want %q", outcome.Text, want)
	}
	if outcome.Failed {
		t.Error("Failed = true, want false")
	}
}
