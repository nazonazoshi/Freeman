package agent_test

import (
	"errors"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
)

// saveModelsPricing は models.json にモデル単価を保存する。
func (f *fixture) saveModelsPricing(t *testing.T, providerName, model string, pricing provider.Pricing) {
	t.Helper()
	store := provider.NewModelsStore(f.home)
	file, err := store.Load()
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	entry := file.Providers[providerName]
	models := make([]provider.Model, 0, len(entry.Models)+1)
	replaced := false
	for _, candidate := range entry.Models {
		if candidate.ID == model {
			candidate.Pricing = &pricing
			replaced = true
		}
		models = append(models, candidate)
	}
	if !replaced {
		models = append(models, provider.Model{ID: model, Pricing: &pricing})
	}
	entry.Models = models
	file.Providers[providerName] = entry
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
}

// TestPricingResolutionOrder は R-CST-2 / R-CST-3 の単価解決順を確認する。
//
// model_overrides > models.json > 不明（コスト 0 ではなく $?）の順で解決する。
func TestPricingResolutionOrder(t *testing.T) {
	million := 1_000_000
	tests := []struct {
		name          string
		override      *config.Pricing
		modelsPricing *provider.Pricing
		wantCost      *float64
	}{
		{
			name:          "model_overrides が models.json より優先される",
			override:      &config.Pricing{Input: 3},
			modelsPricing: &provider.Pricing{Input: 9},
			wantCost:      new(float64(3)),
		},
		{
			name:          "models.json の単価で計算する",
			modelsPricing: &provider.Pricing{Input: 2},
			wantCost:      new(float64(2)),
		},
		{
			name:     "単価不明はコスト 0 ではなく不明",
			wantCost: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			if test.override != nil {
				f.cfg.ModelOverrides = map[string]config.ModelOverride{
					"kimi-k3": {Pricing: *test.override},
				}
			}
			if test.modelsPricing != nil {
				f.saveModelsPricing(t, "opencode-go", "kimi-k3", *test.modelsPricing)
			}
			f.chat.push(step{
				text: "完了しました",
				usage: &provider.Usage{
					PromptTokens: million, CompletionTokens: 0, TotalTokens: million,
				},
			})

			outcome := f.runTurn(t.Context(), f.newAgent(), "見積り")
			switch test.wantCost {
			case nil:
				if outcome.Usage.CostKnown || outcome.Usage.CostUSD != nil {
					t.Fatalf("Usage = %+v, want 不明", outcome.Usage)
				}
				turn := f.turn(t, outcome.TurnID)
				if turn.CostKnown || turn.CostUSD != nil {
					t.Errorf("DB のターン = %+v, want cost 不明", turn)
				}
				lines := modelTraceLines(readTrace(t, f.session))
				usage, ok := lines[len(lines)-1]["usage"].(map[string]any)
				if !ok {
					t.Fatalf("トレースに usage がありません: %v", lines[len(lines)-1])
				}
				if known, _ := usage["cost_known"].(bool); known {
					t.Errorf("トレースの cost_known = true, want false")
				}
			default:
				if !outcome.Usage.CostKnown || outcome.Usage.CostUSD == nil {
					t.Fatalf("Usage = %+v, want コスト判明", outcome.Usage)
				}
				if got := *outcome.Usage.CostUSD; got != *test.wantCost {
					t.Errorf("CostUSD = %v, want %v", got, *test.wantCost)
				}
				turn := f.turn(t, outcome.TurnID)
				if !turn.CostKnown || turn.CostUSD == nil || *turn.CostUSD != *test.wantCost {
					t.Errorf("DB のターン = %+v, want cost %v", turn, *test.wantCost)
				}
			}
		})
	}
}

// TestZeroCostKnownPreserved は usage.cost が 0 でも判明として残り、
// list_cost / allowance は取り込まずトレースにも出さないことを確認する。
func TestZeroCostKnownPreserved(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{
		text: "できました",
		usage: &provider.Usage{
			PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120,
			Cost: 0, CostKnown: true,
		},
	})

	outcome := f.runTurn(t.Context(), f.newAgent(), "利用量を確認")
	if !outcome.Usage.CostKnown || outcome.Usage.CostUSD == nil || *outcome.Usage.CostUSD != 0 {
		t.Fatalf("Usage = %+v, want cost 0 で判明", outcome.Usage)
	}

	lines := modelTraceLines(readTrace(t, f.session))
	usage, ok := lines[len(lines)-1]["usage"].(map[string]any)
	if !ok {
		t.Fatalf("トレースに usage がありません: %v", lines[len(lines)-1])
	}
	if _, ok := usage["list_cost"]; ok {
		t.Errorf("トレースに list_cost が残っています: %v", usage)
	}
	if _, ok := usage["allowance"]; ok {
		t.Errorf("トレースに allowance が残っています: %v", usage)
	}

	// DB は usage.cost を保存する。
	turn := f.turn(t, outcome.TurnID)
	if !turn.CostKnown || turn.CostUSD == nil || *turn.CostUSD != 0 {
		t.Errorf("DB のターン = %+v, want cost 0", turn)
	}
	if turn.PromptTokens != 100 || turn.CompletionTokens != 20 {
		t.Errorf("DB のトークン = %+v", turn)
	}
}

// TestZeroUsageTurnHasKnownZeroCost はモデル応答を得ずに失敗したターン（消費トークン 0）が
// コスト不明ではなく 0 として確定されることを確認する。
func TestZeroUsageTurnHasKnownZeroCost(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{startErr: errors.New("HTTP 400")})

	outcome := f.runTurn(t.Context(), f.newAgent(), "失敗するターン")
	if !outcome.Usage.CostKnown || outcome.Usage.CostUSD == nil || *outcome.Usage.CostUSD != 0 {
		t.Fatalf("Usage = %+v, want CostKnown=true, CostUSD=0", outcome.Usage)
	}
	turn := f.turn(t, outcome.TurnID)
	if !turn.CostKnown || turn.CostUSD == nil || *turn.CostUSD != 0 {
		t.Errorf("DB のターン = %+v, want cost 0 で判明", turn)
	}
}
