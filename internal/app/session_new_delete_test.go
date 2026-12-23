package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"freeman/internal/testutil"
	"freeman/internal/web/chat"
)

// sessionNewProvider は 1 回目に tool_invoke(session_new, delete_current=true)、
// 2 回目に本文を返す SSE スタブ。
func sessionNewProvider(t *testing.T, arguments string) *httptest.Server {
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
			if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
		if index == 0 {
			call, err := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0,
						"id":    "call_new",
						"type":  "function",
						"function": map[string]any{
							"name":      "tool_invoke",
							"arguments": fmt.Sprintf(`{"name":"session_new","arguments":%s}`, arguments),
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

// TestSessionNewDeleteCurrentThroughAgent は session_new の delete_current=true が
// tool_invoke → agent の通知 → chat.Service の削除予約 → ターン確定後の trash まで
// 実経路で通ることを固定する。
func TestSessionNewDeleteCurrentThroughAgent(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := sessionNewProvider(t, `{"mode":"create","delete_current":true}`)
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)

	sessionID := createSession(t, b, t.TempDir())

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{
		"text": "このセッションは消して、新しいセッションで作業してください",
	})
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
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	stream, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	events := readSSE(t, stream)

	// session_created が SSE に届き、新セッションへ切り替えられる。
	var newSessionID string
	for _, event := range events {
		if event.Name == "session_created" {
			newSessionID, _ = event.Data["session_id"].(string)
		}
	}
	if newSessionID == "" {
		t.Fatalf("session_created イベントがありません: %v", events)
	}

	// ターン確定後に旧セッションがゴミ箱へ移され、画面は 404 になる。
	if !testutil.EventuallyWithin(10*time.Second, func() bool {
		status, _ := b.get("/sessions/" + sessionID)
		return status == http.StatusNotFound
	}) {
		t.Fatal("旧セッションがゴミ箱へ移されませんでした")
	}

	// 新セッションは生きている。
	if status, _ := b.get("/sessions/" + newSessionID); status != http.StatusOK {
		t.Fatalf("新セッション画面のステータス = %d, want 200", status)
	}
}
