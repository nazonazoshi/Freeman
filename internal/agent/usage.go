package agent

import (
	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/session"
)

// tokenPriceDivisor は単価（100 万トークンあたり USD）の除数。
const tokenPriceDivisor = 1_000_000.0

// turnUsage は 1 ターン分の利用量の合算値（R-AGT-7 / R-CST-1）。
type turnUsage struct {
	prompt         int
	completion     int
	cached         int
	cacheWrite     int
	cost           float64
	costKnown      bool
	lastPrompt     int
	lastCached     int
	lastCompletion int
	// contextWindow は RunExistingTurn がターン開始時に 1 回だけ解決して設定する
	// モデルの文脈長。不明なら 0。ターン中は変わらない。
	// 未設定のまま session() を呼ばないこと（利用量・status の変換はすべて
	// RunExistingTurn 経由を前提にし、loopState を直接組むテストも値を設定する）。
	contextWindow int
}

// add は 1 回のモデル呼び出しの利用量を合算する。
//
// コストはプロバイダが返した usage.cost を優先し、無ければモデル単価で計算する（R-CST-2）。
// どちらも無ければ不明のままにする（R-CST-3）。
func (u *turnUsage) add(usage *provider.Usage, pricing *config.Pricing) {
	if usage == nil {
		return
	}
	u.prompt += usage.PromptTokens
	u.completion += usage.CompletionTokens
	u.cached += usage.CachedTokens
	u.cacheWrite += usage.CacheWriteTokens
	u.lastPrompt = usage.PromptTokens
	u.lastCached = usage.CachedTokens
	u.lastCompletion = usage.CompletionTokens

	if usage.CostKnown {
		u.cost += usage.Cost
		u.costKnown = true
		return
	}
	if pricing != nil {
		u.cost += pricingCost(usage, *pricing)
		u.costKnown = true
	}
}

// pricingCost は単価から 1 回分のコストを計算する。
//
// prompt_tokens はキャッシュ読取・書込を含むため、通常入力は差し引いてから計算する。
func pricingCost(usage *provider.Usage, pricing config.Pricing) float64 {
	billableInput := max(usage.PromptTokens-usage.CachedTokens-usage.CacheWriteTokens, 0)
	return (float64(billableInput)*pricing.Input +
		float64(usage.CachedTokens)*pricing.CachedInput +
		float64(usage.CacheWriteTokens)*pricing.CacheWrite +
		float64(usage.CompletionTokens)*pricing.Output) / tokenPriceDivisor
}

// session はターン確定に渡す利用量へ変換する。
//
// failed は失敗・中断で確定するターンかを表す。モデル応答を得ずに失敗・中断した
// ターン（消費トークン 0）はコスト 0 として確定する。応答を得たターンの
// コスト不明は不明のまま残す（R-CST-3）。
func (u turnUsage) session(failed bool) session.Usage {
	costKnown := u.costKnown
	cost := u.cost
	if failed && !costKnown && u.prompt == 0 && u.completion == 0 && u.cached == 0 && u.cacheWrite == 0 {
		costKnown = true
		cost = 0
	}
	usage := session.Usage{
		PromptTokens:     u.prompt,
		CompletionTokens: u.completion,
		CachedTokens:     u.cached,
		CacheWriteTokens: u.cacheWrite,
		ContextTokens:    u.lastPrompt + u.lastCompletion,
		ContextWindow:    u.contextWindow,
		LastPromptTokens: u.lastPrompt,
		LastCachedTokens: u.lastCached,
		CostKnown:        costKnown,
	}
	if costKnown {
		usage.CostUSD = &cost
	}
	return usage
}
