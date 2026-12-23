package provider_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/transcript"
)

// TestModelProtocolRoutesPerModel は同一クライアント内でモデルごとに
// /chat/completions と /responses を振り分けることを確認する（A92・A94）。
func TestModelProtocolRoutesPerModel(t *testing.T) {
	var mu sync.Mutex
	paths := []string{}
	bodies := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		model, _ := decoded["model"].(string)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies[model] = decoded
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/responses" {
			writeSSE(w,
				`{"type":"response.output_text.delta","delta":"resp-ok"}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			)
			return
		}
		writeSSE(w,
			`{"choices":[{"delta":{"content":"chat-ok"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
			`[DONE]`,
		)
	}))
	defer server.Close()

	// プロファイルは Chat 既定。Responses モデルだけモデル単位で上書きする。
	client := newClient(t, "opencode-go", config.ProviderConfig{
		Protocol: "openai-chat",
		BaseURL:  server.URL,
		APIKey:   "key-1",
	}, provider.Options{ModelProtocols: map[string]string{
		"subq-savant-1.4-free":   "openai-responses",
		"deepseek-v4.1-flash":    "openai-chat",
		"qwen3.8-max":            "messages",
		"text-embedding-3-small": "embeddings",
	}})

	run := func(model string) provider.Event {
		t.Helper()
		events, err := client.Stream(t.Context(), provider.Request{
			Model:    model,
			Messages: []transcript.Message{{Role: "user", Content: transcript.TextContent("hi")}},
		})
		if err != nil {
			t.Fatalf("Stream(%s) に失敗しました: %v", model, err)
		}
		collected := collectEvents(t, events)
		if len(collected) == 0 {
			t.Fatalf("Stream(%s) のイベントが空です", model)
		}
		return collected[len(collected)-1]
	}

	// Chat モデル → /chat/completions、stream_options を送ること（A92・A94）。
	last := run("deepseek-v4.1-flash")
	if last.Kind != provider.EventDone || last.Text != "chat-ok" {
		t.Fatalf("Chat モデル: last = %+v, want EventDone chat-ok", last)
	}
	mu.Lock()
	chatBody := bodies["deepseek-v4.1-flash"]
	mu.Unlock()
	if _, ok := chatBody["messages"]; !ok {
		t.Errorf("Chat モデルに messages がありません: %v", chatBody)
	}
	if _, ok := chatBody["stream_options"]; !ok {
		t.Errorf("Chat モデルで stream_options が送られていません: %v", chatBody)
	}
	if _, ok := chatBody["input"]; ok {
		t.Errorf("Chat モデルに input が含まれています: %v", chatBody)
	}

	// Responses モデル → /responses、stream_options を送らないこと（A92・A94）。
	last = run("subq-savant-1.4-free")
	if last.Kind != provider.EventDone || last.Text != "resp-ok" {
		t.Fatalf("Responses モデル: last = %+v, want EventDone resp-ok", last)
	}
	mu.Lock()
	respBody := bodies["subq-savant-1.4-free"]
	mu.Unlock()
	if _, ok := respBody["input"]; !ok {
		t.Errorf("Responses モデルに input がありません: %v", respBody)
	}
	if _, ok := respBody["stream_options"]; ok {
		t.Errorf("Responses モデルで stream_options が送られています: %v", respBody)
	}
	if _, ok := respBody["messages"]; ok {
		t.Errorf("Responses モデルに messages が含まれています: %v", respBody)
	}
	if respBody["store"] != false {
		t.Errorf("Responses モデル store = %v, want false", respBody["store"])
	}

	// 未登録モデル → プロファイル既定（Chat）へフォールバックする（A91）。
	last = run("unknown-model")
	if last.Kind != provider.EventDone {
		t.Fatalf("未登録モデル: last = %+v, want EventDone", last)
	}

	mu.Lock()
	gotPaths := append([]string{}, paths...)
	mu.Unlock()
	wantPaths := []string{"/chat/completions", "/responses", "/chat/completions"}
	if strings.Join(gotPaths, ",") != strings.Join(wantPaths, ",") {
		t.Errorf("paths = %v, want %v", gotPaths, wantPaths)
	}
}

// TestUnsupportedModelProtocolRejected は対応外プロトコルのモデルが
// ネットワーク送信前にエラーになることを確認する（A93）。
func TestUnsupportedModelProtocolRejected(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{
		Protocol: "openai-chat",
		BaseURL:  server.URL,
		APIKey:   "key-1",
	}, provider.Options{ModelProtocols: map[string]string{
		"qwen3.8-max":            "messages",
		"text-embedding-3-small": "embeddings",
		"handedited":             "responses", // 手編集の上流名は対応外として扱う
		"blank":                  "   ",       // 空白だけはフォールバック（既定）になる
	}})

	for _, model := range []string{"qwen3.8-max", "text-embedding-3-small", "handedited"} {
		events, err := client.Stream(t.Context(), provider.Request{
			Model:    model,
			Messages: []transcript.Message{{Role: "user", Content: transcript.TextContent("hi")}},
		})
		if events != nil {
			t.Errorf("Stream(%s) がイベントを返しています（対応外は戻り値エラーのはず）", model)
		}
		if err == nil {
			t.Fatalf("Stream(%s) が成功しています（対応外エラーのはず）", model)
			continue
		}
		if !strings.Contains(err.Error(), model) {
			t.Errorf("Stream(%s) のエラー = %q, モデル ID が含まれていません", model, err)
		}
	}

	// 空白だけの指定はプロファイル既定（Chat）へ落ちる。サーバは SSE を返さないため
	// EventError になるが、少なくとも送信前エラーにはならずリクエストは飛ぶ。
	events, err := client.Stream(t.Context(), provider.Request{
		Model:    "blank",
		Messages: []transcript.Message{{Role: "user", Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Stream(blank) が送信前エラーになっています: %v", err)
	}
	collected := collectEvents(t, events)
	if len(collected) == 0 || collected[len(collected)-1].Kind != provider.EventError {
		t.Fatalf("Stream(blank) の終端 = %+v, want EventError（SSE でない応答のため）", collected)
	}
	if hits.Load() != 1 {
		t.Errorf("HTTP ヒット数 = %d, want 1（対応外モデルでは飛ばないこと）", hits.Load())
	}
}
