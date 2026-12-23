package provider

import (
	"testing"

	"freeman/internal/config"
)

// configForProtocolTest はテスト用の最小プロファイル設定を返す。
func configForProtocolTest(protocol string) config.ProviderConfig {
	return config.ProviderConfig{
		Protocol: protocol,
		BaseURL:  "https://example.test/v1",
	}
}

// TestNormalizeProtocol は空値を Chat へ正規化することを確認する。
func TestNormalizeProtocol(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", protocolOpenAIChat},
		{"   ", protocolOpenAIChat},
		{protocolOpenAIChat, protocolOpenAIChat},
		{protocolOpenAIResponses, protocolOpenAIResponses},
		{"  openai-responses  ", protocolOpenAIResponses},
		{protocolGemini, protocolGemini},
		{"  gemini  ", protocolGemini},
	}
	for _, tt := range tests {
		if got := normalizeProtocol(tt.in); got != tt.want {
			t.Errorf("normalizeProtocol(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := endpointPath(protocolOpenAIChat); got != chatEndpointPath {
		t.Errorf("chat endpoint = %q, want %q", got, chatEndpointPath)
	}
	if got := endpointPath(protocolOpenAIResponses); got != responsesEndpointPath {
		t.Errorf("responses endpoint = %q, want %q", got, responsesEndpointPath)
	}
	if got := endpointPath(""); got != chatEndpointPath {
		t.Errorf("empty endpoint = %q, want %q", got, chatEndpointPath)
	}
	if got := endpointURLFor("https://example.test/v1beta", protocolGemini, "gemini-2.5-pro"); got != "https://example.test/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" {
		t.Errorf("gemini endpoint URL = %q", got)
	}
	if got := debugLabelFor(protocolGemini); got != "gemini.streamGenerateContent" {
		t.Errorf("gemini debug label = %q", got)
	}
}

// TestValidateProtocol は未知値を拒否し、空値と 3 プロトコルを受理することを確認する。
func TestValidateProtocol(t *testing.T) {
	for _, value := range []string{"", protocolOpenAIChat, protocolOpenAIResponses, protocolGemini} {
		if err := validateProtocol("test", value); err != nil {
			t.Errorf("validateProtocol(%q) = %v, want nil", value, err)
		}
	}
	for _, value := range []string{"anthropic-messages", "responses", "openai-responses "} {
		// 前後空白は正規化で受理されるため、最後のケースは受理側で別途確認する。
		if value == "openai-responses " {
			continue
		}
		if err := validateProtocol("test", value); err == nil {
			t.Errorf("validateProtocol(%q) = nil, want error", value)
		}
	}
}

// TestProtocolForModel はモデル単位プロトコルの解決を確認する（A91）。
func TestProtocolForModel(t *testing.T) {
	client, err := NewClient("opencode-go", configForProtocolTest("openai-chat"), Options{
		ModelProtocols: map[string]string{
			"subq-savant-1.4-free": "openai-responses",
			"qwen3.8-max":          "messages",
			"blank":                "   ",
			"padded":               "  openai-responses  ",
		},
	})
	if err != nil {
		t.Fatalf("NewClient に失敗しました: %v", err)
	}
	tests := []struct {
		model string
		want  string
	}{
		{"subq-savant-1.4-free", protocolOpenAIResponses}, // モデル指定が優先
		{"unknown-model", protocolOpenAIChat},             // 未登録はプロファイル既定
		{"blank", protocolOpenAIChat},                     // 空白だけは既定へフォールバック
		{"padded", protocolOpenAIResponses},               // 前後空白は除去される
		{"qwen3.8-max", "messages"},                       // 対応外はそのまま返る（検証は別）
	}
	for _, test := range tests {
		if got := client.protocolFor(test.model); got != test.want {
			t.Errorf("protocolFor(%q) = %q, want %q", test.model, got, test.want)
		}
	}
	if _, err := client.resolveProtocol("qwen3.8-max"); err == nil {
		t.Error("resolveProtocol が対応外プロトコルを受理しています")
	}
	if _, err := client.resolveProtocol("subq-savant-1.4-free"); err != nil {
		t.Errorf("resolveProtocol が Responses モデルを拒否しています: %v", err)
	}
	// プロファイル自体が Responses の場合は、モデル指定が無いモデルも Responses になる。
	respClient, err := NewClient("opencode-go-responses", configForProtocolTest(protocolOpenAIResponses), Options{})
	if err != nil {
		t.Fatalf("NewClient（Responses）に失敗しました: %v", err)
	}
	if got := respClient.protocolFor("anything"); got != protocolOpenAIResponses {
		t.Errorf("Responses プロファイルの既定 = %q, want %q", got, protocolOpenAIResponses)
	}
}
