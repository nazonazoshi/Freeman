package provider_test

import (
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/db"
	"freeman/internal/provider"
)

// newModelsStoreDB は一時 DB にマイグレーションを適用した DB 版ストアを返す。
func newModelsStoreDB(t *testing.T) *provider.ModelsStore {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "freeman.sqlite"))
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	return provider.NewModelsStoreDB(database)
}

// TestModelsStoreDBRoundTrip は DB 版ストアの保存内容が Load で往復することを確認する。
func TestModelsStoreDBRoundTrip(t *testing.T) {
	store := newModelsStoreDB(t)

	// 空テーブルからは空の ModelsFile を返す（エラーにしない）。
	empty, err := store.Load()
	if err != nil {
		t.Fatalf("空テーブルの Load に失敗しました: %v", err)
	}
	if empty.Version != 1 || len(empty.Providers) != 0 || !empty.UpdatedAt.IsZero() {
		t.Fatalf("空テーブル時の内容 = %+v", empty)
	}

	updatedAt := time.Date(2026, 12, 1, 12, 34, 56, 789_000_000, time.UTC)
	pricing := provider.Pricing{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}
	original := &provider.ModelsFile{
		Version:   1,
		UpdatedAt: updatedAt,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				ModelsURL:    "https://openrouter.ai/api/v1/models",
				DefaultModel: "alpha/model",
				Models: []provider.Model{
					{ID: "alpha/model", Name: "Alpha", Protocol: "openai-responses",
						ContextLength: 200000, Pricing: &pricing,
						ReasoningEfforts: []string{"low", "high"}, ReasoningSupported: new(true),
						VisionSupported: new(true)},
					{ID: "beta/model", Name: "Beta", ContextWindow: 100000, Disabled: true,
						ReasoningSupported: new(false), VisionSupported: new(false)},
					{ID: "gamma/model"},
				},
			},
			"opencode-go": {
				DefaultModel: "kimi-k3",
				Models:       []provider.Model{{ID: "kimi-k3", ContextLength: 400000}},
			},
		},
	}
	if err := store.Save(t.Context(), original); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	if loaded.Version != 1 {
		t.Errorf("Version = %d, want 1", loaded.Version)
	}
	if !loaded.UpdatedAt.Equal(updatedAt) {
		t.Errorf("UpdatedAt = %v, want %v", loaded.UpdatedAt, updatedAt)
	}
	if len(loaded.Providers) != 2 {
		t.Fatalf("Providers = %+v", loaded.Providers)
	}

	entry := loaded.Providers["openrouter"]
	if entry.ModelsURL != original.Providers["openrouter"].ModelsURL ||
		entry.DefaultModel != "alpha/model" {
		t.Errorf("entry = %+v", entry)
	}
	// ordinal 順に並ぶこと。
	if len(entry.Models) != 3 || entry.Models[0].ID != "alpha/model" ||
		entry.Models[1].ID != "beta/model" || entry.Models[2].ID != "gamma/model" {
		t.Fatalf("モデル順 = %+v", entry.Models)
	}
	alpha := entry.Models[0]
	if alpha.Name != "Alpha" || alpha.Protocol != "openai-responses" || alpha.ContextLength != 200000 {
		t.Errorf("alpha = %+v", alpha)
	}
	if alpha.Pricing == nil || *alpha.Pricing != pricing {
		t.Errorf("alpha.Pricing = %+v, want %+v", alpha.Pricing, pricing)
	}
	if len(alpha.ReasoningEfforts) != 2 || alpha.ReasoningEfforts[0] != "low" || alpha.ReasoningEfforts[1] != "high" {
		t.Errorf("alpha.ReasoningEfforts = %v", alpha.ReasoningEfforts)
	}
	if alpha.ReasoningSupported == nil || !*alpha.ReasoningSupported {
		t.Errorf("alpha.ReasoningSupported = %v, want true", alpha.ReasoningSupported)
	}
	if alpha.VisionSupported == nil || !*alpha.VisionSupported {
		t.Errorf("alpha.VisionSupported = %v, want true", alpha.VisionSupported)
	}
	if alpha.Disabled {
		t.Error("alpha が無効化されています")
	}

	beta := entry.Models[1]
	if beta.ContextWindow != 100000 || !beta.Disabled {
		t.Errorf("beta = %+v", beta)
	}
	if beta.Pricing != nil {
		t.Errorf("beta.Pricing = %+v, want nil", beta.Pricing)
	}
	if beta.ReasoningSupported == nil || *beta.ReasoningSupported {
		t.Errorf("beta.ReasoningSupported = %v, want false", beta.ReasoningSupported)
	}
	if beta.VisionSupported == nil || *beta.VisionSupported {
		t.Errorf("beta.VisionSupported = %v, want false", beta.VisionSupported)
	}
	if beta.ReasoningEfforts != nil {
		t.Errorf("beta.ReasoningEfforts = %v, want nil", beta.ReasoningEfforts)
	}

	gamma := entry.Models[2]
	if gamma.ReasoningSupported != nil || gamma.VisionSupported != nil || gamma.Pricing != nil || gamma.Disabled {
		t.Errorf("gamma = %+v", gamma)
	}

	// 複数プロバイダが壊れていないこと。
	goEntry, ok := loaded.Providers["opencode-go"]
	if !ok || len(goEntry.Models) != 1 || goEntry.Models[0].ID != "kimi-k3" ||
		goEntry.DefaultModel != "kimi-k3" || goEntry.Models[0].ContextLength != 400000 {
		t.Errorf("opencode-go = %+v", goEntry)
	}

	// Entry / Pricing / ContextLength 等の読み取り経路でも DB 内容が見えること。
	if got, ok := store.Pricing("openrouter", "alpha/model"); !ok || got == nil || got.Output != 15 {
		t.Errorf("Pricing = %+v, %v", got, ok)
	}
	if _, ok := store.Pricing("openrouter", "beta/model"); ok {
		t.Error("単価が無いモデルで ok=true です")
	}
	if length, ok := store.ContextLength("openrouter", "beta/model"); !ok || length != 100000 {
		t.Errorf("ContextLength = %d, %v", length, ok)
	}
	if model, ok := store.DefaultModel("openrouter"); !ok || model != "alpha/model" {
		t.Errorf("DefaultModel = %q, %v", model, ok)
	}
}

// TestModelsStoreDBSaveReplacesAll は「含まれないプロバイダは保持される」ことを確認する。
// 呼び出し側は Load→1プロバイダだけ書き換え→Save の形なので、含まれない他プロバイダを
// 消さないのが正しい（競合で他プロバイダの更新を消さないため）。
func TestModelsStoreDBSaveReplacesAll(t *testing.T) {
	store := newModelsStoreDB(t)
	first := &provider.ModelsFile{
		Version:   1,
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Providers: map[string]provider.ProviderModels{
			"a": {Models: []provider.Model{{ID: "a-model"}}},
			"b": {Models: []provider.Model{{ID: "b-model"}}},
		},
	}
	if err := store.Save(t.Context(), first); err != nil {
		t.Fatalf("1 回目の Save に失敗しました: %v", err)
	}
	second := &provider.ModelsFile{
		Version:   1,
		UpdatedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Providers: map[string]provider.ProviderModels{
			"a": {Models: []provider.Model{{ID: "a2-model"}}},
		},
	}
	if err := store.Save(t.Context(), second); err != nil {
		t.Fatalf("2 回目の Save に失敗しました: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	if len(loaded.Providers) != 2 {
		t.Fatalf("マージ後の Providers = %+v", loaded.Providers)
	}
	entry, ok := loaded.Providers["a"]
	if !ok || len(entry.Models) != 1 || entry.Models[0].ID != "a2-model" {
		t.Errorf("置換後の a = %+v", entry)
	}
	if _, exists := loaded.Providers["b"]; !exists {
		t.Error("含まれないプロバイダ b が消えています（保持されるべき）")
	}
}

// TestModelsStoreDBSaveZeroUpdatedAt は時刻ゼロのとき現在時刻が入ることを確認する。
func TestModelsStoreDBSaveZeroUpdatedAt(t *testing.T) {
	store := newModelsStoreDB(t)
	before := time.Now().UTC().Truncate(time.Millisecond)
	file := &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"a": {Models: []provider.Model{{ID: "a-model"}}},
		},
	}
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	if loaded.UpdatedAt.IsZero() || loaded.UpdatedAt.Before(before) {
		t.Errorf("UpdatedAt = %v, before = %v", loaded.UpdatedAt, before)
	}
	if err := store.Save(t.Context(), nil); err == nil {
		t.Error("nil の Save が成功しています")
	}
}
