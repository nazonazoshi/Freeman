package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"freeman/internal/config"
	"freeman/internal/mcp"
	"freeman/internal/mcp/mcptest"
	"freeman/internal/web/chat"
)

// mcpToolProvider は 1 回目に指定のツール呼び出し、2 回目に本文を返す SSE スタブ。
func mcpToolProvider(t *testing.T, toolName, arguments string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	step := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		index := step
		step++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		write := func(payload string) {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		}
		if index == 0 {
			call, err := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0,
						"id":    "call_mcp",
						"type":  "function",
						"function": map[string]any{
							"name":      toolName,
							"arguments": arguments,
						},
					}},
				}}},
			})
			if err != nil {
				t.Errorf("tool_calls の JSON 変換に失敗しました: %v", err)
				return
			}
			write(string(call))
			write(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
			write("[DONE]")
			return
		}
		write(`{"choices":[{"index":0,"delta":{"content":"完了しました"}}]}`)
		write(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4}}`)
		write("[DONE]")
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server
}

// runMCPToolTurn は MCP ツールを 1 回呼ぶターンを実行し、セッション ID と SSE イベントを返す。
func runMCPToolTurn(t *testing.T, b *browser, cwd string) (string, []sseEvent) {
	t.Helper()
	sessionID := createSession(t, b, cwd)
	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "検索して"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
	}
	req, err := http.NewRequest(http.MethodGet, b.base+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	stream, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	return sessionID, readSSE(t, stream)
}

// sessionFile はセッションディレクトリのファイルを読む。
func sessionFile(t *testing.T, home, sessionID, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "sessions", sessionID, name))
	if err != nil {
		t.Fatalf("%s の読み込みに失敗しました: %v", name, err)
	}
	return string(data)
}

// newMCPFlowServer は MCP サーバ・キャッシュ・Manager を用意し、サーバを組み立てる。
func newMCPFlowServer(
	t *testing.T, cfg *config.Config, mcpServerURL string, headers, env map[string]string, logger *slog.Logger,
) *httptest.Server {
	t.Helper()
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: mcpServerURL, Headers: headers, Env: env},
	}
	mcptest.WriteCache(t, cfg.MCP.CacheFile, map[string]mcptest.CacheServer{
		"docs": {
			ConfigSHA256: cfg.MCP.Servers["docs"].ConfigSHA256(),
			Tools:        []string{"search_code"},
		},
	})
	manager := mcp.New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("MCP の読み込みに失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	return newChatTestServerWithMCP(t, cfg, logger, manager)
}

// TestMCPToolTurnThroughAgent は実 Manager を配線した実経路で MCP ツールを呼ぶ（A39 / A40）。
//
// SSE の tool イベント・transcript・trace・画面のすべてに結果が現れることを確かめる。
func TestMCPToolTurnThroughAgent(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, mcpToolProvider(t, "mcp__docs__search_code", `{"q":"hi"}`).URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newMCPFlowServer(t, cfg, mcptest.NewServer(t, nil).URL, nil, nil, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)

	sessionID, events := runMCPToolTurn(t, b, t.TempDir())

	// SSE の tool イベントに開始と完了が出る（A14 と同じ形）。
	// 開始は tool_invoke、完了は対象ツール名になるため、行の対応付けは tool_call_id で行う。
	// ID が無いと画面の「実行中」が完了へ変わらず残る。
	var started, completed bool
	var startedID, completedID any
	for _, event := range events {
		if event.Name != "tool" {
			continue
		}
		if event.Data["name"] != "mcp__docs__search_code" {
			t.Errorf("tool イベントの name = %v", event.Data["name"])
		}
		switch event.Data["state"] {
		case "started":
			started = true
		case "completed":
			completed = true
		}
		if event.Data["state"] == "completed" {
			completedID = event.Data["tool_call_id"]
		} else {
			startedID = event.Data["tool_call_id"]
		}
	}
	if !started || !completed {
		t.Fatalf("tool イベントが揃っていません: %v", events)
	}
	if startedID == nil || startedID == "" || startedID != completedID {
		t.Errorf("tool_call_id = 開始 %v / 完了 %v, want 同じ非空の値", startedID, completedID)
	}

	// transcript に平坦化した結果が残る（A39）。
	transcript := sessionFile(t, cfg.Home, sessionID, "transcript.json")
	if !strings.Contains(transcript, "OK: mcp__docs__search_code (no content)") {
		t.Errorf("transcript に MCP ツールの結果がありません")
	}
	// trace のツール行に由来（server / transport / tool）が載る（§12.8）。
	trace := sessionFile(t, cfg.Home, sessionID, "trace.jsonl")
	if !strings.Contains(trace, `"mcp":{"server":"docs","transport":"http","tool":"search_code"}`) {
		t.Errorf("trace に mcp フィールドがありません: %s", trace)
	}
	// 画面にもツール実行が出る。
	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d", status)
	}
	if !strings.Contains(page, "mcp__docs__search_code") {
		t.Error("画面に MCP ツールの実行がありません")
	}
}

// TestMCPSecretsNeverReachLogsTraceOrHTML は A45 を 1 本で監査する。
//
// env / headers の秘密情報が、ログ・trace・transcript・HTML（セッション画面と /options）の
// いずれにも現れないことを確かめる。ヘッダが実際に送られることは
// internal/mcp の TestHTTPHeadersAreExpanded が固定している。
func TestMCPSecretsNeverReachLogsTraceOrHTML(t *testing.T) {
	const secret = "TOP-SECRET-TOKEN"
	cfg := newTestConfig(t)
	useFakeProvider(cfg, mcpToolProvider(t, "mcp__docs__search_code", `{"q":"hi"}`).URL)
	var logs safeBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	server := newMCPFlowServer(t, cfg, mcptest.NewServer(t, nil).URL,
		map[string]string{"Authorization": "Bearer " + secret},
		map[string]string{"DOCS_TOKEN": secret},
		logger,
	)
	b := newBrowser(t, server, cfg.Server.BasePath)

	sessionID, _ := runMCPToolTurn(t, b, t.TempDir())
	_, sessionPage := b.get("/sessions/" + sessionID)
	_, optionsPage := b.get("/options/providers")

	surfaces := map[string]string{
		"ログ":         logs.String(),
		"trace":      sessionFile(t, cfg.Home, sessionID, "trace.jsonl"),
		"transcript": sessionFile(t, cfg.Home, sessionID, "transcript.json"),
		"セッション画面":    sessionPage,
		"/options":   optionsPage,
	}
	for name, body := range surfaces {
		for _, leaked := range []string{secret, "Bearer ", "DOCS_TOKEN", "Authorization"} {
			if strings.Contains(body, leaked) {
				t.Errorf("%s に %q が出ています", name, leaked)
			}
		}
	}
}
