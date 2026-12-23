package provider

import (
	"encoding/json"
	"math"
	"strconv"
)

// Usage は 1 回のモデル呼び出しの利用量を正規化した値（R-CST-1）。
//
// 入力・出力・キャッシュ読取・キャッシュ書込の 4 区分を必ず埋める。
// プロバイダ固有の list_cost / allowance は表示しないため取り込まない。
type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens,omitempty"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	Cost             float64 `json:"cost"`
	CostKnown        bool    `json:"cost_known"`
}

// NormalizeUsage はプロバイダごとに異なる usage を正規化する。
// 数値項目が 1 つも取れなければ ok=false を返す。
func NormalizeUsage(raw map[string]any) (Usage, bool) {
	if len(raw) == 0 {
		return Usage{}, false
	}
	usage := Usage{}
	standard := normalizeStandardUsage(raw, &usage)
	// 標準の usage 項目が無くても、OpenCode の付帯情報だけで埋まる場合がある。
	opencode := normalizeOpenCodeUsage(raw, &usage, standard)
	// found は「どちらかの系統で数値項目を 1 つ以上取れたか」の合成。
	found := standard.found || opencode

	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage, found
}

// usageFields は標準の usage 項目で埋まった区分。OpenCode の付帯情報は、
// ここで埋まっていない区分だけを補う。
//
// found は数値項目を 1 つ以上取れたかを表す（NormalizeUsage の戻り値の合成に使う）。
type usageFields struct {
	promptSet     bool
	completionSet bool
	reasoningSet  bool
	cachedSet     bool
	cacheWriteSet bool
	found         bool
}

// normalizeStandardUsage は標準の usage 項目（OpenAI 形式と Anthropic 形式）を usage へ写す。
func normalizeStandardUsage(raw map[string]any, usage *Usage) usageFields {
	fields := usageFields{}

	if value, ok := intField(raw, "prompt_tokens"); ok {
		usage.PromptTokens, fields.promptSet, fields.found = value, true, true
	}
	if value, ok := intField(raw, "completion_tokens"); ok {
		usage.CompletionTokens, fields.completionSet, fields.found = value, true, true
	}
	if value, ok := intField(raw, "total_tokens"); ok {
		usage.TotalTokens, fields.found = value, true
	}
	if details, ok := objectField(raw, "prompt_tokens_details"); ok {
		if value, ok := intField(details, "cached_tokens"); ok {
			usage.CachedTokens, fields.cachedSet, fields.found = value, true, true
		}
	}
	if details, ok := objectField(raw, "completion_tokens_details"); ok {
		if value, ok := intField(details, "reasoning_tokens"); ok {
			usage.ReasoningTokens, fields.reasoningSet, fields.found = value, true, true
		}
	}
	// Responses API（input_tokens / output_tokens 等）は標準キーが無い場合だけ使う（§4.8）。
	if !fields.promptSet {
		if value, ok := intField(raw, "input_tokens"); ok {
			usage.PromptTokens, fields.promptSet, fields.found = value, true, true
		}
	}
	if !fields.completionSet {
		if value, ok := intField(raw, "output_tokens"); ok {
			usage.CompletionTokens, fields.completionSet, fields.found = value, true, true
		}
	}
	if details, ok := objectField(raw, "input_tokens_details"); ok {
		if !fields.cachedSet {
			if value, ok := intField(details, "cached_tokens"); ok {
				usage.CachedTokens, fields.cachedSet, fields.found = value, true, true
			}
		}
		if !fields.cacheWriteSet {
			if value, ok := intField(details, "cache_write_tokens"); ok {
				usage.CacheWriteTokens, fields.cacheWriteSet, fields.found = value, true, true
			}
		}
	}
	if details, ok := objectField(raw, "output_tokens_details"); ok {
		if !fields.reasoningSet {
			if value, ok := intField(details, "reasoning_tokens"); ok {
				usage.ReasoningTokens, fields.reasoningSet, fields.found = value, true, true
			}
		}
	}
	// OpenRouter（Anthropic 系）のキャッシュ内訳。
	if !fields.cachedSet {
		if value, ok := intField(raw, "cache_read_input_tokens"); ok {
			usage.CachedTokens, fields.cachedSet, fields.found = value, true, true
		}
	}
	if value, ok := intField(raw, "cache_creation_input_tokens"); ok {
		usage.CacheWriteTokens, fields.cacheWriteSet, fields.found = value, true, true
	}
	if cost, ok := numberField(raw, "cost"); ok && cost >= 0 {
		usage.Cost, usage.CostKnown, fields.found = cost, true, true
	}
	return fields
}

// normalizeOpenCodeUsage は OpenCode Go の付帯情報（usage.opencode）を usage へ写す。
//
// 標準の usage 項目が取れている区分は上書きしない。数値項目を 1 つ以上取れたかを返す。
func normalizeOpenCodeUsage(raw map[string]any, usage *Usage, fields usageFields) bool {
	opencode, ok := objectField(raw, "opencode")
	if !ok {
		return false
	}
	found := false
	if tokens, ok := objectField(opencode, "tokens"); ok {
		if value, ok := intField(tokens, "input"); ok && !fields.promptSet {
			usage.PromptTokens, found = value, true
		}
		if value, ok := intField(tokens, "output"); ok && !fields.completionSet {
			usage.CompletionTokens, found = value, true
		}
		if value, ok := intField(tokens, "reasoning"); ok && !fields.reasoningSet {
			usage.ReasoningTokens, found = value, true
		}
		if value, ok := intField(tokens, "cache_read"); ok && !fields.cachedSet {
			usage.CachedTokens, found = value, true
		}
		if !fields.cacheWriteSet {
			written := 0
			writeFound := false
			for _, key := range []string{"cache_write_5m", "cache_write_1h"} {
				if value, ok := intField(tokens, key); ok {
					written += value
					writeFound = true
				}
			}
			if writeFound {
				usage.CacheWriteTokens, found = written, true
			}
		}
	}
	return found
}

// numberField はオブジェクトの数値項目を返す。
func numberField(object map[string]any, key string) (float64, bool) {
	value, ok := object[key]
	if !ok {
		return 0, false
	}
	return numberValue(value)
}

// firstNumberField は候補キーのうち最初に見つかった数値項目を返す。
func firstNumberField(object map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := numberField(object, key); ok {
			return value, true
		}
	}
	return 0, false
}

// intField はオブジェクトの整数項目を返す。
func intField(object map[string]any, key string) (int, bool) {
	value, ok := numberField(object, key)
	if !ok {
		return 0, false
	}
	return int(value), true
}

// objectField はオブジェクトの入れ子オブジェクトを返す。
func objectField(object map[string]any, key string) (map[string]any, bool) {
	nested, ok := object[key].(map[string]any)
	return nested, ok
}

// numberValue は数値として扱える値を float64 へ変換する。
func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	case string:
		parsed, err := strconv.ParseFloat(typed, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}
