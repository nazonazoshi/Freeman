package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/provider"
	"freeman/internal/transcript"
)

// benchPrefixHash はベンチマークの結果の退避先（最適化による削除を防ぐ）。
var benchPrefixHash string

// BenchmarkCachePrefixHash はプレフィックスハッシュ（prefix.go）のコストを測る（R5）。
func BenchmarkCachePrefixHash(b *testing.B) {
	tools := make([]provider.Tool, 0, 10)
	for range 10 {
		tools = append(tools, provider.Tool{Type: "function", Function: provider.ToolFunction{Name: "tool", Description: strings.Repeat("x", 200), Parameters: json.RawMessage(`{}`)}})
	}
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("harness note")},
		{Role: transcript.RoleUser, Content: transcript.TextContent(strings.Repeat("hello ", 100))},
	}
	for b.Loop() {
		hash, err := cachePrefixHash("system prompt", tools, messages)
		if err != nil {
			b.Fatalf("cachePrefixHash が失敗しました: %v", err)
		}
		benchPrefixHash = hash
	}
}
