package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestNormalizeUsage はプロバイダごとの usage を 4 区分へ正規化する（R-CST-1）。
func TestNormalizeUsage(t *testing.T) {
	tests := []struct {
		name  string
		raw   string
		want  Usage
		found bool
	}{
		{
			name: "Chat Completions 標準",
			raw: `{
				"prompt_tokens": 120,
				"completion_tokens": 30,
				"total_tokens": 150,
				"prompt_tokens_details": {"cached_tokens": 100},
				"completion_tokens_details": {"reasoning_tokens": 12},
				"cost": 0.0042
			}`,
			want: Usage{
				PromptTokens: 120, CompletionTokens: 30, TotalTokens: 150,
				ReasoningTokens: 12, CachedTokens: 100,
				Cost: 0.0042, CostKnown: true,
			},
			found: true,
		},
		{
			name: "OpenRouter Anthropic のキャッシュ内訳",
			raw: `{
				"prompt_tokens": 2000,
				"completion_tokens": 80,
				"cache_read_input_tokens": 1800,
				"cache_creation_input_tokens": 20
			}`,
			want: Usage{
				PromptTokens: 2000, CompletionTokens: 80, TotalTokens: 2080,
				CachedTokens: 1800, CacheWriteTokens: 20,
			},
			found: true,
		},
		{
			name: "OpenCode Go の opencode 拡張",
			raw: `{
				"cost": 0,
				"opencode": {
					"list_cost": 0.12,
					"allowance": {"used": 0.05, "limit": 10, "remaining": 9.95},
					"tokens": {
						"input": 900,
						"output": 50,
						"reasoning": 10,
						"cache_read": 400,
						"cache_write_5m": 30,
						"cache_write_1h": 20
					}
				}
			}`,
			want: Usage{
				PromptTokens: 900, CompletionTokens: 50, TotalTokens: 950,
				ReasoningTokens: 10, CachedTokens: 400, CacheWriteTokens: 50,
				Cost: 0, CostKnown: true,
			},
			found: true,
		},
		{
			name: "標準項目が opencode.tokens より優先される",
			raw: `{
				"prompt_tokens": 10,
				"completion_tokens": 5,
				"opencode": {"tokens": {"input": 999, "output": 999}}
			}`,
			want:  Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
			found: true,
		},
		{
			name:  "数値が無い usage",
			raw:   `{"truncated": true}`,
			want:  Usage{},
			found: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var raw map[string]any
			decoder := json.NewDecoder(strings.NewReader(test.raw))
			decoder.UseNumber()
			if err := decoder.Decode(&raw); err != nil {
				t.Fatalf("JSON の解析に失敗しました: %v", err)
			}
			got, found := NormalizeUsage(raw)
			if found != test.found {
				t.Fatalf("found = %v, want %v", found, test.found)
			}
			if !test.found {
				return
			}
			if got.PromptTokens != test.want.PromptTokens ||
				got.CompletionTokens != test.want.CompletionTokens ||
				got.TotalTokens != test.want.TotalTokens ||
				got.ReasoningTokens != test.want.ReasoningTokens ||
				got.CachedTokens != test.want.CachedTokens ||
				got.CacheWriteTokens != test.want.CacheWriteTokens ||
				got.Cost != test.want.Cost ||
				got.CostKnown != test.want.CostKnown {
				t.Errorf("usage = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestNormalizeUsageOpenCodeTokensOnly は list_cost / allowance を取り込まず、
// opencode.tokens の標準区分だけを補うことを確認する。
func TestNormalizeUsageOpenCodeTokensOnly(t *testing.T) {
	var raw map[string]any
	decoder := json.NewDecoder(strings.NewReader(`{
		"opencode": {
			"list_cost": "0.5",
			"allowance": 0.25,
			"tokens": {"input": 1, "output": 2}
		}
	}`))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		t.Fatalf("JSON の解析に失敗しました: %v", err)
	}
	usage, ok := NormalizeUsage(raw)
	if !ok {
		t.Fatal("usage を正規化できませんでした")
	}
	if usage.PromptTokens != 1 || usage.CompletionTokens != 2 {
		t.Errorf("usage = %+v, want tokens のみ反映", usage)
	}
	if usage.CostKnown {
		t.Error("cost が無いのに CostKnown が true です")
	}
}

// benchUsage はベンチマークの結果の退避先。代入しないとコンパイラが呼び出しを
// 削除しうる（go-guidelines testing.md「Benchmark Pitfalls」）。
var benchUsage Usage

// BenchmarkNormalizeUsage は代表的な usage（標準 + キャッシュ内訳 + OpenCode の付帯情報）
// の正規化コストを測る。
func BenchmarkNormalizeUsage(b *testing.B) {
	raw := map[string]any{
		"prompt_tokens":               float64(1200),
		"completion_tokens":           float64(300),
		"total_tokens":                float64(1500),
		"cost":                        float64(0.0042),
		"cache_read_input_tokens":     float64(1000),
		"cache_creation_input_tokens": float64(20),
		"prompt_tokens_details":       map[string]any{"cached_tokens": float64(1000)},
		"completion_tokens_details":   map[string]any{"reasoning_tokens": float64(120)},
		"opencode": map[string]any{
			"tokens":    map[string]any{"input": float64(1200), "output": float64(300)},
			"list_cost": float64(0.0042),
		},
	}
	for b.Loop() {
		usage, ok := NormalizeUsage(raw)
		if !ok {
			b.Fatal("usage を正規化できませんでした")
		}
		benchUsage = usage
	}
}
