package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/transcript"
)

// fastRetry はテストで待ち時間を最小にしたリトライ方針を返す。
func fastRetry(requestMax, streamMax int, idle time.Duration) *provider.RetryPolicy {
	return &provider.RetryPolicy{
		RequestMaxRetries: requestMax,
		StreamMaxRetries:  streamMax,
		IdleTimeout:       idle,
		BaseDelay:         time.Millisecond,
		MaxDelay:          5 * time.Millisecond,
	}
}

// newClient はテスト用クライアントを作る。
func newClient(t *testing.T, name string, profile config.ProviderConfig, opts provider.Options) *provider.Client {
	t.Helper()
	if profile.Protocol == "" {
		profile.Protocol = "openai-chat"
	}
	if profile.UserAgent == "" {
		profile.UserAgent = config.DefaultUserAgent
	}
	if profile.TimeoutSeconds == 0 {
		profile.TimeoutSeconds = 5
	}
	if opts.Retry == nil {
		opts.Retry = fastRetry(0, 0, time.Second)
	}
	client, err := provider.NewClient(name, profile, opts)
	if err != nil {
		t.Fatalf("クライアントの作成に失敗しました: %v", err)
	}
	return client
}

// writeSSE は SSE の data 行を書き出してフラッシュする。
func writeSSE(w http.ResponseWriter, payloads ...string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	for _, payload := range payloads {
		if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
			return
		}
		flusher.Flush()
	}
}

// collectEvents はチャネルを閉じるまでイベントを集める。
func collectEvents(t *testing.T, events <-chan provider.Event) []provider.Event {
	t.Helper()
	collected := make([]provider.Event, 0, 8)
	// 2 MiB 超のリクエストを -race 下で処理するテストがあり、高負荷時に 5 秒を超えるため余裕を持たせる。
	timeout := time.After(30 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return collected
			}
			collected = append(collected, event)
		case <-timeout:
			t.Fatal("イベントの受信がタイムアウトしました")
		}
	}
}

// streamRequests は簡易なメッセージ列を返す。
func streamRequests() provider.Request {
	return provider.Request{
		Model:  "kimi-k3",
		System: "system prompt",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.TextContent("hello")},
		},
	}
}

// findEvent は指定種別の最初のイベント位置を返す。無ければ -1。
func findEvent(events []provider.Event, kind provider.EventKind) int {
	for index, event := range events {
		if event.Kind == kind {
			return index
		}
	}
	return -1
}

// TestStreamSendsOpenCodeHeadersAndAccumulates は A20 の契約を確認する。
func TestStreamSendsOpenCodeHeadersAndAccumulates(t *testing.T) {
	var mu sync.Mutex
	var gotHeader http.Header
	var gotBody map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotHeader = r.Header.Clone()
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSE(w,
			`{"choices":[{"delta":{"role":"assistant","content":"He"}}]}`,
			`{"choices":[{"delta":{"content":"llo"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15,"cost":0,`+
				`"opencode":{"list_cost":0.02,"allowance":{"used":0.01,"limit":10},`+
				`"tokens":{"input":99,"output":99,"cache_read":4,"cache_write_5m":1,"cache_write_1h":1}}}}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		APIKey:        "oc_sk_test",
		SessionHeader: "x-opencode-session",
		UserAgent:     "freeman/0.1",
		RequestExtra:  map[string]any{"stream_options": map[string]any{"include_usage": true}},
	}, provider.Options{SessionID: "sess-1"})

	request := streamRequests()
	request.Tools = []provider.Tool{{
		Type:     "function",
		Function: provider.ToolFunction{Name: "bash", Description: "run", Parameters: json.RawMessage(`{"type":"object"}`)},
	}}
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	mu.Lock()
	header, body := gotHeader, gotBody
	mu.Unlock()

	if got := header.Get("Authorization"); got != "Bearer oc_sk_test" {
		t.Errorf("Authorization = %q", got)
	}
	if got := header.Get("x-opencode-session"); got != "sess-1" {
		t.Errorf("x-opencode-session = %q, want sess-1", got)
	}
	if got := header.Get("User-Agent"); got != "freeman/0.1" {
		t.Errorf("User-Agent = %q", got)
	}
	if got := header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("Accept = %q", got)
	}

	if got := body["model"]; got != "kimi-k3" {
		t.Errorf("model = %v", got)
	}
	if got := body["stream"]; got != true {
		t.Errorf("stream = %v", got)
	}
	if got := body["tool_choice"]; got != "auto" {
		t.Errorf("tool_choice = %v, want auto", got)
	}
	if got := body["parallel_tool_calls"]; got != false {
		t.Errorf("parallel_tool_calls = %v, want false", got)
	}
	streamOptions, _ := body["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Errorf("stream_options.include_usage = %v, want true", body["stream_options"])
	}
	if _, exists := body["prompt_cache_key"]; exists {
		t.Error("prompt_cache_key を送っています（R-PRV-6）")
	}
	if _, exists := body["tools"]; !exists {
		t.Error("tools が送信されていません")
	}

	if len(collected) < 4 {
		t.Fatalf("イベント数 = %d, want 4 以上: %+v", len(collected), collected)
	}
	text := ""
	for _, event := range collected {
		if event.Kind == provider.EventDelta {
			text += event.Text
		}
	}
	if text != "Hello" {
		t.Errorf("delta の合計 = %q, want Hello", text)
	}
	usageIndex := findEvent(collected, provider.EventUsage)
	if usageIndex < 0 {
		t.Fatal("usage イベントがありません")
	}
	usage := collected[usageIndex].Usage
	if usage == nil {
		t.Fatal("usage が nil です")
	}
	if usage.PromptTokens != 12 || usage.CompletionTokens != 3 || usage.CachedTokens != 4 ||
		usage.CacheWriteTokens != 2 || !usage.CostKnown || usage.Cost != 0 {
		t.Errorf("usage = %+v", usage)
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone {
		t.Fatalf("最後のイベント = %s, want done", done.Kind)
	}
	if done.Text != "Hello" {
		t.Errorf("done.Text = %q, want Hello", done.Text)
	}
	if done.FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q", done.FinishReason)
	}
	if len(done.ToolCalls) != 1 || done.ToolCalls[0].ID != "call_1" ||
		done.ToolCalls[0].Function.Name != "bash" ||
		done.ToolCalls[0].Function.Arguments != `{"command":"ls"}` {
		t.Errorf("tool_calls = %+v", done.ToolCalls)
	}
	if done.Usage == nil || done.Usage.PromptTokens != 12 {
		t.Errorf("done.Usage = %+v", done.Usage)
	}
}

// TestStreamSendsSystemPromptFirst は system プロンプトを messages の先頭に 1 件だけ差し込むことを確認する。
func TestStreamSendsSystemPromptFirst(t *testing.T) {
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{BaseURL: server.URL}, provider.Options{})
	events, err := client.Stream(t.Context(), provider.Request{
		Model:  "kimi-k3",
		System: "system prompt",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.TextContent("hello")},
		},
	})
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collectEvents(t, events)

	var payload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		t.Fatalf("リクエスト本文の解析に失敗しました: %v", err)
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("メッセージ数 = %d, want 2: %s", len(payload.Messages), rawBody)
	}
	if payload.Messages[0].Role != "system" || payload.Messages[0].Content != "system prompt" {
		t.Errorf("先頭メッセージ = %+v, want system", payload.Messages[0])
	}
	if payload.Messages[1].Role != "user" {
		t.Errorf("2 番目のメッセージ = %+v, want user", payload.Messages[1])
	}
}

// TestStreamReplaysReasoningContent は推論内容を返すサーバーへの 2 回目のリクエストに
// reasoning_content が入ることを確認する（R-PRV-7 の例外）。
func TestStreamReplaysReasoningContent(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		bodies = append(bodies, payload)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"reasoning_content":"じっさいの推論","content":"回答"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "commandcode-goat", config.ProviderConfig{BaseURL: server.URL}, provider.Options{SessionID: "sess-1"})
	messages := []transcript.Message{{Role: transcript.RoleUser, Content: transcript.TextContent("hello")}}

	// 1 回目: 推論内容を含む tool_calls 応答を受け取る。
	request := streamRequests()
	request.Messages = messages
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("1 回目の Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone {
		t.Fatalf("1 回目の最後のイベント = %+v, want done", done)
	}
	if done.Reasoning != "じっさいの推論" || done.ReasoningField != "reasoning_content" {
		t.Errorf("done の推論内容 = %q / %q, want じっさいの推論 / reasoning_content", done.Reasoning, done.ReasoningField)
	}

	// transcript 形式で assistant メッセージを作り、2 回目のリクエストへ渡す。
	messages = append(messages, transcript.Message{
		Role:      transcript.RoleAssistant,
		Content:   transcript.TextContent("回答"),
		ToolCalls: done.ToolCalls,
		Reasoning: &transcript.Reasoning{
			Text:     done.Reasoning,
			Field:    done.ReasoningField,
			Provider: "commandcode-goat",
			Model:    request.Model,
		},
	}, transcript.Message{Role: transcript.RoleTool, Content: transcript.TextContent("ok"), ToolCallID: "call_1"})

	replay := streamRequests()
	replay.Messages = messages
	events, err = client.Stream(t.Context(), replay)
	if err != nil {
		t.Fatalf("2 回目の Stream に失敗しました: %v", err)
	}
	collectEvents(t, events)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("リクエスト回数 = %d, want 2", len(bodies))
	}
	second, ok := bodies[1]["messages"].([]any)
	if !ok || len(second) < 4 {
		t.Fatalf("2 回目の messages が不正です: %v", bodies[1]["messages"])
	}
	// messages は system, user, assistant, tool の順。
	var assistant map[string]any
	for _, entry := range second {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := item["role"].(string); role == "assistant" {
			assistant = item
			break
		}
	}
	if assistant == nil {
		t.Fatalf("2 回目の messages に assistant がありません: %v", second)
	}
	if got := assistant["reasoning_content"]; got != "じっさいの推論" {
		t.Errorf("2 回目の reasoning_content = %v, want じっさいの推論", got)
	}
	// 1 回目のリクエストには推論系フィールドが無い。
	first, ok := bodies[0]["messages"].([]any)
	if !ok || len(first) < 1 {
		t.Fatalf("1 回目の messages が不正です: %v", bodies[0]["messages"])
	}
	encodedFirst, err := json.Marshal(bodies[0])
	if err != nil {
		t.Fatalf("1 回目の本文の JSON 変換に失敗しました: %v", err)
	}
	for _, field := range transcript.ReasoningFields {
		if strings.Contains(string(encodedFirst), `"`+field+`"`) {
			t.Errorf("1 回目のリクエストに %q が入っています: %s", field, encodedFirst)
		}
	}
}

// TestStreamDoesNotReplayOtherModelReasoning は別モデルの推論内容を送らないことを確認する。
func TestStreamDoesNotReplayOtherModelReasoning(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "commandcode-goat", config.ProviderConfig{BaseURL: server.URL}, provider.Options{SessionID: "sess-1"})
	request := streamRequests()
	request.Messages = []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("hello")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("answer"),
			Reasoning: &transcript.Reasoning{
				Text:     "別のモデルの推論",
				Field:    "reasoning_content",
				Provider: "opencode-go",
				Model:    "subq-savant-1.4-free",
			}},
	}
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collectEvents(t, events)

	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("本文の JSON 変換に失敗しました: %v", err)
	}
	for _, field := range transcript.ReasoningFields {
		if strings.Contains(string(encoded), `"`+field+`"`) {
			t.Errorf("別モデルの推論内容が送られています（%q）: %s", field, encoded)
		}
	}
}

// TestStreamRequiresSessionHeader は OpenCode Go のセッションヘッダ欠落を送信前に止める（R-PRV-9）。
func TestStreamRequiresSessionHeader(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		SessionHeader: "x-opencode-session",
	}, provider.Options{})

	events, err := client.Stream(t.Context(), streamRequests())
	if err == nil {
		if events != nil {
			collectEvents(t, events)
		}
		t.Fatal("セッション ID 無しで送信できてしまいました")
	}
	if !strings.Contains(err.Error(), "x-opencode-session") {
		t.Errorf("エラーに必要なヘッダ名がありません: %v", err)
	}
	if hits.Load() != 0 {
		t.Errorf("送信前エラーのはずが %d 回リクエストしています", hits.Load())
	}
}

// TestStreamRetriesRateLimitWithRetryAfter は 429 を Retry-After 付きで再試行する（R-PRV-3）。
func TestStreamRetriesRateLimitWithRetryAfter(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limited"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL: server.URL,
		APIKey:  "sk-or-test",
	}, provider.Options{Retry: fastRetry(2, 0, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Errorf("試行回数 = %d, want 2", got)
	}
	if findEvent(collected, provider.EventSnapshot) >= 0 {
		t.Error("配信前の再試行で snapshot を送っています")
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "ok" {
		t.Errorf("最後のイベント = %+v", done)
	}
}

// TestStreamStopsAfterRequestRetryBudget は再試行上限で打ち切る（R-PRV-3）。
func TestStreamStopsAfterRequestRetryBudget(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(1, 0, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Errorf("試行回数 = %d, want 2（初回 + 1 回再試行）", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError || last.Err == nil {
		t.Fatalf("最後のイベント = %+v, want error", last)
	}
	if !strings.Contains(last.Err.Error(), "HTTP 503") {
		t.Errorf("エラー = %v", last.Err)
	}
}

// TestStreamDoesNotRetryUnauthorizedAndMasksKey は 401 を再試行せず、鍵を出さない（R-CFG-3）。
func TestStreamDoesNotRetryUnauthorizedAndMasksKey(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid api key: oc_sk_secret","code":"invalid_api_key"}}`)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		APIKey:        "oc_sk_secret",
		SessionHeader: "x-opencode-session",
	}, provider.Options{SessionID: "sess-1", Retry: fastRetry(4, 0, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 1 {
		t.Errorf("試行回数 = %d, want 1", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError {
		t.Fatalf("最後のイベント = %+v, want error", last)
	}
	message := last.Err.Error()
	if strings.Contains(message, "oc_sk_secret") {
		t.Errorf("エラーに API キーが含まれています: %v", message)
	}
	if !strings.Contains(message, "API キーまたは利用権限") {
		t.Errorf("利用者向けの文言がありません: %v", message)
	}
}

// TestStreamRetriesWithoutStreamOptionsOn400 は 400 時に stream_options を外して 1 回再送する（R-PRV-5）。
func TestStreamRetriesWithoutStreamOptionsOn400(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		mu.Lock()
		bodies = append(bodies, decoded)
		mu.Unlock()

		if _, exists := decoded["stream_options"]; exists {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"choices":[{"delta":{"content":"ok"}}]}`, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 0, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	mu.Lock()
	sent := append([]map[string]any(nil), bodies...)
	mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("リクエスト数 = %d, want 2", len(sent))
	}
	if _, exists := sent[1]["stream_options"]; exists {
		t.Error("2 回目にも stream_options を送っています")
	}
	if sent[1]["tool_choice"] != "auto" {
		t.Errorf("2 回目の tool_choice = %v, want auto", sent[1]["tool_choice"])
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventDone || last.Text != "ok" {
		t.Errorf("最後のイベント = %+v", last)
	}
}

// TestStreamAnnotatesVisionHintOnImage400 は、画像を含むリクエストへの 400 に
// ビジョン非対応の診断ヒントを足すことを確認する（R-PRV-13）。
//
// モデル一覧に vision 情報が無いプロバイダでは事前ゲートが働かないため、
// 400 の時点で原因の見込みを伝える。
func TestStreamAnnotatesVisionHintOnImage400(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"The provider rejected this request.","type":"invalid_request_error"}}`)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 0, time.Second)})

	imagePart := transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
		URL:    "data:image/png;base64,iVBORw0KGgo=",
		Detail: "auto",
	}}
	req := provider.Request{
		Model:  "meta/muse-ember-1.1",
		System: "system prompt",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.PartsContent(
				transcript.Part{Type: "text", Text: "説明して"},
				imagePart,
			)},
		},
	}
	events, err := client.Stream(t.Context(), req)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	var errEvent *provider.Event
	for i := range collected {
		if collected[i].Kind == provider.EventError {
			errEvent = &collected[i]
			break
		}
	}
	if errEvent == nil {
		t.Fatalf("エラーイベントがありません: %+v", collected)
	}
	if errEvent.Err == nil {
		t.Fatalf("エラーイベントに原因がありません: %+v", errEvent)
	}
	if !strings.Contains(errEvent.Err.Error(), "vision") {
		t.Errorf("エラーメッセージに vision ヒントがありません: %v", errEvent.Err)
	}
	if !strings.Contains(errEvent.Err.Error(), "invalid_request_error") {
		t.Errorf("エラーメッセージにプロバイダの詳細がありません: %v", errEvent.Err)
	}
}

// TestStreamDoesNotAnnotateVisionHintWithoutImage は、テキストのみのリクエストへの 400 に
// vision ヒントを足さないことを確認する（R-PRV-13）。
func TestStreamDoesNotAnnotateVisionHintWithoutImage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"bad request","type":"invalid_request_error"}`)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 0, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	var errEvent *provider.Event
	for i := range collected {
		if collected[i].Kind == provider.EventError {
			errEvent = &collected[i]
			break
		}
	}
	if errEvent == nil {
		t.Fatalf("エラーイベントがありません: %+v", collected)
	}
	if errEvent.Err == nil {
		t.Fatalf("エラーイベントに原因がありません: %+v", errEvent)
	}
	if strings.Contains(errEvent.Err.Error(), "vision") {
		t.Errorf("テキストのみの 400 に vision ヒントが混ざっています: %v", errEvent.Err)
	}
}

// TestStreamRetryRebaselinesWithSnapshot は途中で切断されたストリームを再試行し、
// 古い delta を破棄させる snapshot を送る（A30 の契約 / R-PRV-3）。
func TestStreamRetryRebaselinesWithSnapshot(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			// [DONE] を送らずに切断する。
			writeSSE(w, `{"choices":[{"delta":{"content":"partial"}}]}`)
			return
		}
		writeSSE(w,
			`{"choices":[{"delta":{"content":"final "}}]}`,
			`{"choices":[{"delta":{"content":"answer"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 1, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	snapshotIndex := findEvent(collected, provider.EventSnapshot)
	if snapshotIndex < 0 {
		t.Fatal("再基準化の snapshot がありません")
	}
	if collected[snapshotIndex].Text != "" {
		t.Errorf("snapshot.Text = %q, want 空", collected[snapshotIndex].Text)
	}
	if snapshotIndex < findEvent(collected, provider.EventDelta) {
		t.Error("snapshot が最初の delta より前に送られています")
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone {
		t.Fatalf("最後のイベント = %+v", done)
	}
	if done.Text != "final answer" {
		t.Errorf("done.Text = %q, want \"final answer\"（古い delta を混ぜない）", done.Text)
	}
	// snapshot より後ろの delta だけを連結すると新しい応答になる。
	rebuilt := ""
	for _, event := range collected[snapshotIndex+1:] {
		if event.Kind == provider.EventDelta {
			rebuilt += event.Text
		}
	}
	if rebuilt != "final answer" {
		t.Errorf("snapshot 後の delta = %q, want \"final answer\"", rebuilt)
	}
}

// TestStreamRetriesOnIdleTimeout は無データのタイムアウトで再試行する（R-PRV-4）。
//
// このテストは synctest へ移していない。idle timeout で応答本文を打ち切ると、
// net/http の transport が本文の drain goroutine を起こし、読み取り中の本文の mutex を
// 待つ。mutex 待ちは bubble の "durably blocked" に数えられないため仮想時間が進まず、
// idle タイマーが発火しない（詳細は docs/old/リファクタリング計画.md §7.10）。
func TestStreamRetriesOnIdleTimeout(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w, `{"choices":[{"delta":{"content":"stalled"}}]}`)
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			return
		}
		writeSSE(w, `{"choices":[{"delta":{"content":"done"}}]}`, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 1, 50*time.Millisecond)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	if findEvent(collected, provider.EventSnapshot) < 0 {
		t.Error("再基準化の snapshot がありません")
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "done" {
		t.Errorf("最後のイベント = %+v", done)
	}
}

// TestPayloadCacheControlOnlyForOpenRouterAnthropic は A28 の配置を確認する。
func TestPayloadCacheControlOnlyForOpenRouterAnthropic(t *testing.T) {
	tests := []struct {
		name     string
		profile  string
		model    string
		wantHits int
	}{
		{name: "openrouter の anthropic", profile: "openrouter", model: "anthropic/claude-sonnet-4.5", wantHits: 2},
		{name: "openrouter の claude", profile: "openrouter", model: "claude-3.5-sonnet", wantHits: 2},
		{name: "openrouter の openai", profile: "openrouter", model: "openai/gpt-4o", wantHits: 0},
		{name: "opencode-go の anthropic", profile: "opencode-go", model: "anthropic/claude-sonnet-4.5", wantHits: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var rawBody []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rawBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				writeSSE(w, "[DONE]")
			}))
			defer server.Close()

			client := newClient(t, test.profile, config.ProviderConfig{
				BaseURL:       server.URL,
				SessionHeader: "x-session-id",
			}, provider.Options{SessionID: "sess-1"})

			request := streamRequests()
			request.Model = test.model
			events, err := client.Stream(t.Context(), request)
			if err != nil {
				t.Fatalf("Stream に失敗しました: %v", err)
			}
			collectEvents(t, events)

			if got := strings.Count(string(rawBody), `"cache_control"`); got != test.wantHits {
				t.Fatalf("cache_control の数 = %d, want %d: %s", got, test.wantHits, rawBody)
			}
			if test.wantHits == 0 {
				return
			}
			var payload struct {
				Messages []struct {
					Content json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(rawBody, &payload); err != nil {
				t.Fatalf("リクエスト本文の解析に失敗しました: %v", err)
			}
			first := string(payload.Messages[0].Content)
			last := string(payload.Messages[len(payload.Messages)-1].Content)
			if !strings.Contains(first, `"cache_control"`) {
				t.Errorf("先頭メッセージに cache_control がありません: %s", first)
			}
			if !strings.Contains(last, `"cache_control"`) {
				t.Errorf("末尾メッセージに cache_control がありません: %s", last)
			}
		})
	}
}

// TestDebugLogAndErrorsMaskSecrets は debug_log とエラーに秘密情報・画像データを出さない（R-TRC-2/4）。
func TestDebugLogAndErrorsMaskSecrets(t *testing.T) {
	var debug bytes.Buffer
	dataURL := "data:image/png;base64,QUEgU0VDUkVU"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"failed with oc_sk_secret"}}`)
	}))
	defer server.Close()

	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		APIKey:        "oc_sk_secret",
		SessionHeader: "x-opencode-session",
		DebugLog:      true,
	}, provider.Options{SessionID: "sess-1", DebugWriter: &debug})

	request := streamRequests()
	request.Messages = append(request.Messages, transcript.Message{
		Role:    "user",
		Content: transcript.PartsContent(transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: dataURL}}),
	})
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError {
		t.Fatalf("最後のイベント = %+v, want error", last)
	}

	output := debug.String()
	for _, secret := range []string{"oc_sk_secret", "QUEgU0VDUkVU", "Bearer oc_sk_secret"} {
		if strings.Contains(last.Err.Error(), secret) {
			t.Errorf("エラーに %q が含まれています: %v", secret, last.Err)
		}
		if strings.Contains(output, secret) {
			t.Errorf("debug_log に %q が含まれています", secret)
		}
	}
	if !strings.Contains(output, "[REDACTED]") {
		t.Errorf("debug_log がマスクされていません: %s", output)
	}
	if !strings.Contains(output, "chat.completions リクエスト") {
		t.Errorf("debug_log にリクエストが記録されていません: %s", output)
	}
}

// TestDebugRequestBodyLimit は debug_log の本文が 1 MiB まで出力されることを確認する。
func TestDebugRequestBodyLimit(t *testing.T) {
	var debug bytes.Buffer
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) == 0 {
			t.Error("リクエスト本文が空です")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{
		BaseURL:  server.URL,
		DebugLog: true,
	}, provider.Options{DebugWriter: &debug})

	// 履歴を 1 MiB 以上に膨らませる。送信自体は通る。
	request := streamRequests()
	request.Model = "kimi-k3"
	request.Messages = []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent(strings.Repeat("a", 2<<20))},
	}
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collectEvents(t, events)

	output := debug.String()
	if !strings.Contains(output, "リクエスト本文（全 ") || !strings.Contains(output, " バイト中 先頭 ") {
		t.Errorf("本文のサイズ表記がありません: %s", truncateForTest(output, 600))
	}
	if !strings.Contains(output, strings.Repeat("a", 64)) {
		t.Error("本文の中身が出力されていません")
	}
	// 出力は上限（1 MiB）+ ラベル等の分だけ増える。2 MiB 全体を出していないことを確認する。
	if len(output) > 2<<20 {
		t.Errorf("debug_log の出力が大きすぎます: %d バイト", len(output))
	}
}

// TestDebugRequestBodyWithinLimit は 1 MiB 以下の本文が切れずに出力されることを確認する。
func TestDebugRequestBodyWithinLimit(t *testing.T) {
	var debug bytes.Buffer
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{
		BaseURL:  server.URL,
		DebugLog: true,
	}, provider.Options{DebugWriter: &debug})

	marker := strings.Repeat("b", 2000)
	request := streamRequests()
	request.Messages = []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent(marker)},
	}
	events, err := client.Stream(t.Context(), request)
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collectEvents(t, events)

	output := debug.String()
	if !strings.Contains(output, strings.Repeat("b", 2000)) {
		t.Error("1 MiB 以下の本文が切れています")
	}
	if !strings.Contains(output, "リクエスト本文（全 ") {
		t.Errorf("サイズ表記がありません: %s", truncateForTest(output, 400))
	}
}

// truncateForTest はテスト失敗時の出力を切り詰める。
func truncateForTest(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "...（省略）"
}

// TestAPIKeyResolutionOrder は api_key → api_key_env → 空 の順を確認する（R-PRV-2）。
func TestAPIKeyResolutionOrder(t *testing.T) {
	t.Setenv("FREEMAN_TEST_PROVIDER_KEY", "env_key")

	tests := []struct {
		name    string
		profile config.ProviderConfig
		want    string
	}{
		{
			name:    "api_key が最優先",
			profile: config.ProviderConfig{APIKey: "profile_key", APIKeyEnv: "FREEMAN_TEST_PROVIDER_KEY"},
			want:    "Bearer profile_key",
		},
		{
			name:    "api_key が空なら環境変数",
			profile: config.ProviderConfig{APIKeyEnv: "FREEMAN_TEST_PROVIDER_KEY"},
			want:    "Bearer env_key",
		},
		{
			name:    "どちらも無ければ認証ヘッダを送らない",
			profile: config.ProviderConfig{},
			want:    "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var authorization atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization.Store(r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "text/event-stream")
				writeSSE(w, "[DONE]")
			}))
			defer server.Close()

			profile := test.profile
			profile.BaseURL = server.URL
			client := newClient(t, "openai-compatible", profile, provider.Options{})

			events, err := client.Stream(t.Context(), streamRequests())
			if err != nil {
				t.Fatalf("Stream に失敗しました: %v", err)
			}
			collectEvents(t, events)

			if got, _ := authorization.Load().(string); got != test.want {
				t.Errorf("Authorization = %q, want %q", got, test.want)
			}
		})
	}
}

// TestStreamCanceledByContext は context の取り消しを中断として伝える。
func TestStreamCanceledByContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"choices":[{"delta":{"content":"partial"}}]}`)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 0, time.Second)})

	ctx, cancel := context.WithCancel(t.Context())
	events, err := client.Stream(ctx, streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	// 最初の delta を待ってから取り消す。
	first := <-events
	if first.Kind != provider.EventDelta {
		t.Fatalf("最初のイベント = %+v, want delta", first)
	}
	cancel()

	rest := collectEvents(t, events)
	if len(rest) == 0 {
		t.Fatal("中断イベントがありません")
	}
	last := rest[len(rest)-1]
	if last.Kind != provider.EventError || !errors.Is(last.Err, context.Canceled) {
		t.Errorf("最後のイベント = %+v, want context.Canceled", last)
	}
}

// TestNewClientRejectsUnsupportedProtocol は対応外プロトコルを拒否する。
func TestNewClientRejectsUnsupportedProtocol(t *testing.T) {
	if _, err := provider.NewClient("custom", config.ProviderConfig{
		Protocol: "anthropic-messages",
		BaseURL:  "https://example.com",
	}, provider.Options{}); err == nil {
		t.Fatal("未対応プロトコルを受理しています")
	}
}

// TestStreamRetriesWhenResponseHeaderStalls は応答ヘッダ待ちも無データとして
// タイムアウトし、再試行することを確認する（R-PRV-4）。
func TestStreamRetriesWhenResponseHeaderStalls(t *testing.T) {
	var attempts atomic.Int32
	// 1 回目のハンドラは応答を書かないため、テスト終了時に明示的に解放する。
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(3 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"choices":[{"delta":{"content":"ok"}}]}`, "[DONE]")
	}))
	defer server.Close()
	defer close(release)

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(1, 0, 50*time.Millisecond)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "ok" {
		t.Errorf("最後のイベント = %+v", done)
	}
}

// TestOpenRouterSessionHeaderOnEveryRequest は R-CCH-2 / A20 の x-session-id を確認する。
//
// モデル一覧と 2 回のストリーミングのすべてで同じセッション ID を送る。
func TestOpenRouterSessionHeaderOnEveryRequest(t *testing.T) {
	var mu sync.Mutex
	headers := make([]http.Header, 0, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"anthropic/claude-sonnet-4.5"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:       server.URL + "/v1",
		ModelsURL:     server.URL + "/v1/models",
		SessionHeader: "x-session-id",
	}, provider.Options{SessionID: "sess-openrouter"})

	if _, err := client.Models(t.Context()); err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	for range 2 {
		events, err := client.Stream(t.Context(), streamRequests())
		if err != nil {
			t.Fatalf("Stream に失敗しました: %v", err)
		}
		collectEvents(t, events)
	}

	mu.Lock()
	recorded := append([]http.Header(nil), headers...)
	mu.Unlock()
	if len(recorded) != 3 {
		t.Fatalf("リクエスト数 = %d, want 3", len(recorded))
	}
	for index, header := range recorded {
		if got := header.Get("x-session-id"); got != "sess-openrouter" {
			t.Errorf("%d 回目の x-session-id = %q, want sess-openrouter", index+1, got)
		}
		if got := header.Get("User-Agent"); got != config.DefaultUserAgent {
			t.Errorf("%d 回目の User-Agent = %q", index+1, got)
		}
	}
}

// TestStreamSendsReasoningEffort は Thinking Level をプロバイダ形式へ変換することを確認する。
func TestStreamSendsReasoningEffort(t *testing.T) {
	tests := []struct {
		name       string
		clientName string
		effort     string
		wantKey    string
		wantValue  string
		absentKey  string
	}{
		{name: "OpenRouter は reasoning.effort", clientName: "openrouter", effort: "high", wantKey: "reasoning", wantValue: "high", absentKey: "reasoning_effort"},
		{name: "OpenAI 互換は reasoning_effort", clientName: "local", effort: "high", wantKey: "reasoning_effort", wantValue: "high", absentKey: "reasoning"},
		{name: "OpenRouter は xhigh も送る", clientName: "openrouter", effort: "xhigh", wantKey: "reasoning", wantValue: "xhigh", absentKey: "reasoning_effort"},
		{name: "OpenAI 互換は max も送る", clientName: "local", effort: "max", wantKey: "reasoning_effort", wantValue: "max", absentKey: "reasoning"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("本文の読み取りに失敗しました: %v", err)
					return
				}
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Errorf("本文の解析に失敗しました: %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				writeSSE(w,
					`{"choices":[{"delta":{"content":"ok"}}]}`,
					`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
					"[DONE]",
				)
			}))
			defer server.Close()

			client := newClient(t, tt.clientName, config.ProviderConfig{
				BaseURL: server.URL, TimeoutSeconds: 5,
			}, provider.Options{})
			request := streamRequests()
			request.ReasoningEffort = tt.effort
			events, err := client.Stream(t.Context(), request)
			if err != nil {
				t.Fatalf("Stream に失敗しました: %v", err)
			}
			collectEvents(t, events)

			if tt.wantKey == "reasoning" {
				reasoning, _ := body["reasoning"].(map[string]any)
				if reasoning["effort"] != tt.wantValue {
					t.Errorf("reasoning = %v, want effort=%s", body["reasoning"], tt.wantValue)
				}
			} else if body[tt.wantKey] != tt.wantValue {
				t.Errorf("%s = %v, want %s", tt.wantKey, body[tt.wantKey], tt.wantValue)
			}
			if _, exists := body[tt.absentKey]; exists {
				t.Errorf("%s を送っています: %v", tt.absentKey, body[tt.absentKey])
			}
		})
	}

	t.Run("OpenRouter は auto/off で reasoning を送らず none で送る", func(t *testing.T) {
		for _, tc := range []struct {
			effort   string
			wantSent bool
		}{
			{effort: "auto", wantSent: false},
			{effort: "off", wantSent: false},
			{effort: "none", wantSent: true},
		} {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatalf("リクエスト読取に失敗しました: %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))

			client := newClient(t, "openrouter", config.ProviderConfig{
				BaseURL: server.URL, TimeoutSeconds: 5,
			}, provider.Options{})
			request := streamRequests()
			request.Model = "google/gemini-4-hydrogen"
			request.ReasoningEffort = tc.effort
			events, err := client.Stream(t.Context(), request)
			if err != nil {
				server.Close()
				t.Fatalf("Stream(%q) に失敗しました: %v", tc.effort, err)
			}
			collectEvents(t, events)
			server.Close()

			_, exists := body["reasoning"]
			if exists != tc.wantSent {
				t.Errorf("effort=%q: reasoning exists=%v, want %v (body=%v)", tc.effort, exists, tc.wantSent, body["reasoning"])
			}
		}
	})
}

// TestStreamRetriesOnSSE502Error は SSE 内の 502 エラーイベント後に再試行して成功することを確認する。
func TestStreamRetriesOnSSE502Error(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w, `{"error":{"message":"The model provider failed while generating this response. Please try again (code: 502).","code":502}}`)
			return
		}
		writeSSE(w, `{"choices":[{"delta":{"content":"recovered"},"finish_reason":"stop"}]}`, "[DONE]")
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventDone || last.Text != "recovered" {
		t.Fatalf("最後のイベント = %+v, want done(recovered)", last)
	}
}

// TestStreamRetriesOnResponsesFailed502 は Responses の response.failed (502) で再試行することを確認する。
func TestStreamRetriesOnResponsesFailed502(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w, `{"type":"response.failed","response":{"error":{"message":"upstream error","code":502}}}`)
			return
		}
		writeSSE(w,
			`{"type":"response.output_text.delta","delta":"ok"}`,
			`{"type":"response.completed","response":{"status":"completed"}}`,
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-responses", config.ProviderConfig{
		Protocol: "openai-responses",
		BaseURL:  server.URL,
	}, provider.Options{Retry: fastRetry(0, 2, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventDone || last.Text != "ok" {
		t.Fatalf("最後のイベント = %+v, want done(ok)", last)
	}
}

// TestStreamDoesNotRetryNonRetryableSSEPattern は設定した除外パターンで 502 を非再試行にできることを確認する。
func TestStreamDoesNotRetryNonRetryableSSEPattern(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"error":{"message":"account suspended","code":502}}`)
	}))
	defer server.Close()

	policy := fastRetry(0, 3, time.Second)
	policy.StreamNonRetryablePatterns = []string{"suspended"}
	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: policy})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 1 {
		t.Fatalf("試行回数 = %d, want 1", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError {
		t.Fatalf("最後のイベント = %+v, want error", last)
	}
}

// TestStreamGivesUpAfterStreamMaxRetriesOnSSE502 は SSE 502 が続いたときに
// stream_max_retries + 1 回で諦めて EventError を返すことを確認する。
func TestStreamGivesUpAfterStreamMaxRetriesOnSSE502(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"error":{"message":"upstream error","code":502}}`)
	}))
	defer server.Close()

	const streamMaxRetries = 2
	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, streamMaxRetries, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != streamMaxRetries+1 {
		t.Fatalf("試行回数 = %d, want %d", got, streamMaxRetries+1)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError || !errors.Is(last.Err, provider.ErrStreamRetryable) {
		t.Fatalf("最後のイベント = %+v, want ErrStreamRetryable の EventError", last)
	}
}

// TestStreamRebaselinesWithSnapshotOnSSE502AfterDelta は delta 配信後の SSE 502 で
// EventSnapshot を送って表示を再基準化し、再試行で成功することを確認する。
func TestStreamRebaselinesWithSnapshotOnSSE502AfterDelta(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w,
				`{"choices":[{"delta":{"content":"partial"}}]}`,
				`{"error":{"message":"upstream error","code":502}}`,
			)
			return
		}
		writeSSE(w,
			`{"choices":[{"delta":{"content":"recovered"},"finish_reason":"stop"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})

	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	snapshotIndex := findEvent(collected, provider.EventSnapshot)
	if snapshotIndex < 0 {
		t.Fatal("再基準化の EventSnapshot が送られていません")
	}
	if deltaIndex := findEvent(collected, provider.EventDelta); deltaIndex < 0 || snapshotIndex < deltaIndex {
		t.Fatalf("EventSnapshot の順序が不正です: delta=%d snapshot=%d", deltaIndex, snapshotIndex)
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "recovered" {
		t.Fatalf("最後のイベント = %+v, want done(recovered)", done)
	}
}

// TestStreamRetriesMalformedToolArguments は不正な JSON 引数を持つ応答を再試行し、
// 正常な応答でターンを継続することを確認する（R-PRV-14 / R-PRV-15）。
func TestStreamRetriesMalformedToolArguments(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w,
				`{"choices":[{"delta":{"content":"partial","tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{broken"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				"[DONE]",
			)
			return
		}
		writeSSE(w,
			`{"choices":[{"delta":{"content":"recovered","tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	if got := findEvent(collected, provider.EventSnapshot); got < 0 {
		t.Fatal("再基準化の EventSnapshot が送られていません")
	}
	if got := findEvent(collected, provider.EventError); got >= 0 {
		t.Fatalf("EventError が送られています: %+v", collected[got])
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "recovered" {
		t.Fatalf("最後のイベント = %+v, want done(recovered)", done)
	}
	if len(done.ToolCalls) != 1 || done.ToolCalls[0].Function.Arguments != `{"command":"ls"}` {
		t.Fatalf("ToolCalls = %+v", done.ToolCalls)
	}
}

// TestStreamGivesUpOnMalformedToolArguments は不正なツール引数が続くと
// stream_max_retries 回の再試行後に EventError になることを確認する。
func TestStreamGivesUpOnMalformedToolArguments(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{broken"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 1, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	if got := findEvent(collected, provider.EventDone); got >= 0 {
		t.Fatal("不正な応答で EventDone が送られています")
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError || last.Err == nil ||
		!strings.Contains(last.Err.Error(), "モデルが解釈できないツール呼び出し") {
		t.Fatalf("最後のイベント = %+v", last)
	}
}

// TestStreamNormalizesEmptyToolArguments は空文字の arguments が "{}" に正規化され、
// 再試行されずに成功することを確認する（R-PRV-14）。
func TestStreamNormalizesEmptyToolArguments(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"ping","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 1 {
		t.Fatalf("試行回数 = %d, want 1", got)
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || len(done.ToolCalls) != 1 ||
		done.ToolCalls[0].Function.Arguments != "{}" {
		t.Fatalf("最後のイベント = %+v", done)
	}
}

// TestStreamDoesNotRetryLengthTruncatedToolCall は長さ上限で切れたツール呼び出しを
// 再試行しないことを確認する（R-PRV-15）。
func TestStreamDoesNotRetryLengthTruncatedToolCall(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"command\":"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 1 {
		t.Fatalf("試行回数 = %d, want 1", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError || last.Err == nil ||
		!strings.Contains(last.Err.Error(), "長さ上限") {
		t.Fatalf("最後のイベント = %+v", last)
	}
}

// TestStreamDoesNotRetryPolicyStopToolCall はコンテンツフィルタ等の終端で
// 展開途中のツール呼び出しを再試行しないことを確認する（R-PRV-15）。
func TestStreamDoesNotRetryPolicyStopToolCall(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"command\":"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"content_filter"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 2, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 1 {
		t.Fatalf("試行回数 = %d, want 1", got)
	}
	last := collected[len(collected)-1]
	if last.Kind != provider.EventError || last.Err == nil ||
		!strings.Contains(last.Err.Error(), "安全上の理由") {
		t.Fatalf("最後のイベント = %+v", last)
	}
}

// TestStreamRetriesMalformedFunctionCallWithoutCalls は終端理由が解釈不能なのに
// ツール呼び出しが 0 件の応答を再試行することを確認する（R-PRV-14 / R-PRV-15）。
func TestStreamRetriesMalformedFunctionCallWithoutCalls(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			writeSSE(w,
				`{"choices":[{"delta":{},"finish_reason":"malformed_function_call"}]}`,
				"[DONE]",
			)
			return
		}
		writeSSE(w,
			`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
			"[DONE]",
		)
	}))
	defer server.Close()

	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: fastRetry(0, 1, time.Second)})
	events, err := client.Stream(t.Context(), streamRequests())
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("試行回数 = %d, want 2", got)
	}
	done := collected[len(collected)-1]
	if done.Kind != provider.EventDone || done.Text != "ok" {
		t.Fatalf("最後のイベント = %+v", done)
	}
}
