package provider_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/transcript"
)

// TestProviderUsesConfigPresetDefaults は config プリセットから作ったクライアントで
// モデル同期 → 既定モデル決定 → ストリーミング の一連を通す結合テスト。
func TestProviderUsesConfigPresetDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	var mu sync.Mutex
	var streamHeader http.Header
	var streamBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"kimi-k3","context_window":256000},{"id":"glm-5.3"}]}`)
		case "/openai/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			streamHeader = r.Header.Clone()
			streamBody = map[string]any{}
			_ = json.Unmarshal(body, &streamBody)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			writeSSE(w,
				`{"choices":[{"delta":{"content":"pong"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6,"cost":0}}`,
				"[DONE]",
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	profile := cfg.Providers["opencode-go"]
	profile.BaseURL = server.URL + "/openai/v1"
	profile.ModelsURL = server.URL + "/v1/models"
	profile.APIKey = "oc_sk_test"

	store := provider.NewModelsStore(home)
	client, err := provider.NewClient("opencode-go", profile, provider.Options{
		SessionID: "ses_20260101-000000-smoke",
		Retry:     fastRetry(0, 0, 2*time.Second),
	})
	if err != nil {
		t.Fatalf("クライアントの作成に失敗しました: %v", err)
	}

	// モデル同期（明示操作）で既定モデルが先頭になる。
	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	if result.DefaultModel != "kimi-k3" {
		t.Fatalf("DefaultModel = %q, want kimi-k3", result.DefaultModel)
	}
	if _, err := os.Stat(filepath.Join(home, provider.ModelsFileName)); err != nil {
		t.Fatalf("models.json が保存されていません: %v", err)
	}

	events, err := client.Stream(t.Context(), provider.Request{
		Model:  result.DefaultModel,
		System: "system prompt",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.TextContent("ping")},
		},
	})
	if err != nil {
		t.Fatalf("Stream に失敗しました: %v", err)
	}
	collected := collectEvents(t, events)
	if collected[len(collected)-1].Kind != provider.EventDone {
		t.Fatalf("最後のイベント = %+v", collected[len(collected)-1])
	}

	mu.Lock()
	header, body := streamHeader, streamBody
	mu.Unlock()
	if got := header.Get("x-opencode-session"); got != "ses_20260101-000000-smoke" {
		t.Errorf("x-opencode-session = %q", got)
	}
	if got := header.Get("User-Agent"); got != config.DefaultUserAgent {
		t.Errorf("User-Agent = %q, want %q", got, config.DefaultUserAgent)
	}
	if body["model"] != "kimi-k3" {
		t.Errorf("model = %v", body["model"])
	}
	streamOptions, _ := body["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Errorf("stream_options = %v", body["stream_options"])
	}
	done := collected[len(collected)-1]
	if done.Usage == nil || !done.Usage.CostKnown {
		t.Errorf("usage を取得できていません: %+v", done.Usage)
	}
}
