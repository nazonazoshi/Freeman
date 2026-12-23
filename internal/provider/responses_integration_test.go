package provider_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/transcript"
)

// TestResponsesRetriesOnServerError は 500 への再試行を確認する（A86 後半）。
func TestResponsesRetriesOnServerError(t *testing.T) {
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"temporary"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSE(w,
			`{"type":"response.output_text.delta","delta":"ok"}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`,
		)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go-responses", config.ProviderConfig{
		Protocol: "openai-responses",
		BaseURL:  server.URL,
		APIKey:   "key-1",
	}, provider.Options{Retry: fastRetry(1, 0, time.Second)})
	events, err := client.Stream(t.Context(), provider.Request{
		Model:    "subq-savant-1.4-free",
		Messages: []transcript.Message{{Role: "user", Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	if attempts != 2 {
		t.Errorf("試行回数 = %d, want 2（500 の再試行）", attempts)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventDone || last.Text != "ok" {
		t.Fatalf("最後のイベント = %+v, want EventDone ok", last)
	}
}

// TestResponsesStreamIntegration は /responses への POST と SSE 終端を確認する（統合）。
func TestResponsesStreamIntegration(t *testing.T) {
	var gotPath string
	var gotHeader http.Header
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSE(w,
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"","status":"in_progress"}}`,
			`{"type":"response.output_text.delta","delta":"Hi"}`,
			`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"command\":\"ls\"}"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"{\"command\":\"ls\"}","status":"completed"}}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"input_tokens_details":{"cached_tokens":1},"output_tokens_details":{"reasoning_tokens":1}}}}`,
		)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go-responses", config.ProviderConfig{
		Protocol:      "openai-responses",
		BaseURL:       server.URL,
		APIKey:        "key-1",
		SessionHeader: "x-opencode-session",
	}, provider.Options{SessionID: "sess-1"})

	events, err := client.Stream(t.Context(), provider.Request{
		Model:  "subq-savant-1.4-free",
		System: "sys",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.TextContent("hi")},
		},
	})
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if gotPath != "/responses" {
		t.Errorf("path = %q, want /responses", gotPath)
	}
	if gotHeader.Get("Authorization") != "Bearer key-1" {
		t.Errorf("Authorization = %q", gotHeader.Get("Authorization"))
	}
	if gotHeader.Get("x-opencode-session") != "sess-1" {
		t.Errorf("x-opencode-session = %q, want sess-1", gotHeader.Get("x-opencode-session"))
	}
	if gotBody["store"] != false {
		t.Errorf("store = %v, want false", gotBody["store"])
	}
	if _, exists := gotBody["stream_options"]; exists {
		t.Errorf("stream_options が含まれています: %v", gotBody["stream_options"])
	}
	if _, exists := gotBody["messages"]; exists {
		t.Errorf("messages キーが残っています（input 形式のはず）")
	}

	last := collected[len(collected)-1]
	if last.Kind != provider.EventDone {
		t.Fatalf("最後のイベント = %+v, want EventDone", last)
	}
	if last.Text != "Hi" || last.FinishReason != "tool_calls" {
		t.Errorf("EventDone = text=%q finish=%q, want Hi/tool_calls", last.Text, last.FinishReason)
	}
	if len(last.ToolCalls) != 1 || last.ToolCalls[0].ID != "call_1" || last.ToolCalls[0].Function.Arguments != `{"command":"ls"}` {
		t.Errorf("ToolCalls = %+v", last.ToolCalls)
	}
	if last.Usage == nil || last.Usage.PromptTokens != 5 || last.Usage.TotalTokens != 7 {
		t.Errorf("Usage = %+v, want prompt5 total7", last.Usage)
	}
	if !strings.Contains(last.Text, "Hi") {
		t.Errorf("Text に Hi が含まれていません: %q", last.Text)
	}
}
