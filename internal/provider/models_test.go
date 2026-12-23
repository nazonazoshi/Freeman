package provider_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/testutil"
)

// bodyAt は index 番目の応答本文を返す。範囲外は最後の本文を返す。
func bodyAt(bodies []string, index int) string {
	if index < 0 || index >= len(bodies) {
		return bodies[len(bodies)-1]
	}
	return bodies[index]
}

// modelsServer は models_url 用のテストサーバを返す。hits でリクエスト数を数える。
func modelsServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

// TestSyncModelsAdoptsFirstModelAndSaves は A23 の契約を確認する。
// 既定モデルが空なら一覧の先頭を採用し、models.json に保存する。
func TestSyncModelsAdoptsFirstModelAndSaves(t *testing.T) {
	server, hits := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-or-test" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"alpha/model","name":"Alpha","context_length":200000,
			 "pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003","input_cache_write":"0.00000375"}},
			{"id":"beta/model","name":"Beta","context_window":100000},
			{"id":"gamma/model","name":"Gamma","limit":{"context":400000,"output":8192}}
		]}`)
	})

	home := t.TempDir()
	store := provider.NewModelsStore(home)
	// 起動時に相当する操作（ストアの読み込み）ではネットワークへ出ない。
	if _, err := store.Load(); err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("起動時にモデル一覧を取得しています: hits=%d", got)
	}

	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:   server.URL,
		APIKey:    "sk-or-test",
		ModelsURL: server.URL + "/models",
	}, provider.Options{})

	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	if result.DefaultModel != "alpha/model" {
		t.Errorf("DefaultModel = %q, want alpha/model", result.DefaultModel)
	}
	if !result.DefaultChanged {
		t.Error("初回の既定モデル決定が DefaultChanged=false です")
	}
	if result.ModelsURL != server.URL+"/models" {
		t.Errorf("ModelsURL = %q", result.ModelsURL)
	}
	if len(result.Models) != 3 || result.Models[0].ID != "alpha/model" || result.Models[1].ID != "beta/model" ||
		result.Models[2].ID != "gamma/model" {
		t.Fatalf("応答順が保たれていません: %+v", result.Models)
	}
	if got := result.Models[0].ContextLength; got != 200000 {
		t.Errorf("context_length = %d", got)
	}
	if got := result.Models[1].ContextWindow; got != 100000 {
		t.Errorf("context_window = %d", got)
	}
	// opencode 系の応答は limit.context で文脈長を返す。
	if got := result.Models[2].ContextLength; got != 400000 {
		t.Errorf("limit.context = %d", got)
	}
	if got := result.Models[2].ContextWindow; got != 0 {
		t.Errorf("limit.context のみのとき ContextWindow = %d, want 0", got)
	}
	pricing := result.Models[0].Pricing
	if pricing == nil || pricing.Input != 3 || pricing.Output != 15 ||
		pricing.CachedInput != 0.3 || pricing.CacheWrite != 3.75 {
		t.Errorf("pricing = %+v", pricing)
	}

	path := filepath.Join(home, provider.ModelsFileName)
	testutil.AssertFileMode(t, path, 0o600)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	for _, key := range []string{`"version"`, `"updated_at"`, `"providers"`, `"default_model"`, `"models_url"`, `"context_length"`, `"context_window"`, `"pricing"`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("models.json に %s がありません: %s", key, data)
		}
	}

	defaultModel, ok := store.DefaultModel("openrouter")
	if !ok || defaultModel != "alpha/model" {
		t.Errorf("保存済み既定モデル = %q, want alpha/model", defaultModel)
	}
	entry, ok := store.Entry("openrouter")
	if !ok || len(entry.Models) != 3 {
		t.Errorf("保存済みモデル = %+v", entry)
	}
}

// TestSyncModelsKeepsAndReplacesDefault は保存済み既定の維持と、一覧から消えた場合の差し替えを確認する。
func TestSyncModelsKeepsAndReplacesDefault(t *testing.T) {
	bodies := []string{
		`{"data":[{"id":"alpha/model"},{"id":"beta/model"}]}`,
		`{"data":[{"id":"beta/model"},{"id":"alpha/model"}]}`,
		`{"data":[{"id":"beta/model"},{"id":"gamma/model"}]}`,
	}
	var index atomic.Int32
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		current := bodyAt(bodies, int(index.Add(1))-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, current)
	})

	store := provider.NewModelsStore(t.TempDir())
	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL: server.URL,
	}, provider.Options{})

	first, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("1 回目の同期に失敗しました: %v", err)
	}
	if first.DefaultModel != "alpha/model" {
		t.Fatalf("1 回目の DefaultModel = %q", first.DefaultModel)
	}

	second, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("2 回目の同期に失敗しました: %v", err)
	}
	if second.DefaultModel != "alpha/model" {
		t.Errorf("2 回目の DefaultModel = %q, want alpha/model（保存値を優先）", second.DefaultModel)
	}
	if second.DefaultChanged {
		t.Error("同じ既定モデルなのに DefaultChanged=true です")
	}

	third, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("3 回目の同期に失敗しました: %v", err)
	}
	if third.DefaultModel != "gamma/model" {
		t.Errorf("3 回目の DefaultModel = %q, want gamma/model（有効な先頭へ差し替え）", third.DefaultModel)
	}
	if !third.DefaultChanged {
		t.Error("差し替え時に DefaultChanged=false です")
	}
}

// TestSyncModelsConfiguredDefaultWins は config の default_model を優先する。
func TestSyncModelsConfiguredDefaultWins(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"alpha/model"},{"id":"beta/model"}]}`)
	})
	store := provider.NewModelsStore(t.TempDir())
	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:      server.URL,
		DefaultModel: "beta/model",
	}, provider.Options{})

	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	if result.DefaultModel != "beta/model" {
		t.Errorf("DefaultModel = %q, want beta/model", result.DefaultModel)
	}
}

// TestSyncModelsEmptyListKeepsCache は空の一覧で既存の models.json を壊さないことを確認する。
func TestSyncModelsEmptyListKeepsCache(t *testing.T) {
	store := provider.NewModelsStore(t.TempDir())
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {DefaultModel: "alpha/model", Models: []provider.Model{{ID: "alpha/model"}}},
		},
	}); err != nil {
		t.Fatalf("初期 models.json の保存に失敗しました: %v", err)
	}

	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	client := newClient(t, "openrouter", config.ProviderConfig{BaseURL: server.URL}, provider.Options{})

	if _, err := client.SyncModels(t.Context(), store); err == nil {
		t.Fatal("空のモデル一覧を成功扱いしています")
	}
	defaultModel, ok := store.DefaultModel("openrouter")
	if !ok || defaultModel != "alpha/model" {
		t.Errorf("既存の既定モデルが失われました: %q, ok=%v", defaultModel, ok)
	}
}

// TestModelsRequestHeadersAndSessionHeader はモデル取得でもセッションヘッダを送ることを確認する。
func TestModelsRequestHeadersAndSessionHeader(t *testing.T) {
	var mu atomic.Value
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Store(r.Header.Clone())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[{"id":"kimi-k3","context_length":256000}]}`)
	})

	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		ModelsURL:     server.URL + "/v1/models",
		APIKey:        "oc_sk_test",
		SessionHeader: "x-opencode-session",
	}, provider.Options{SessionID: "sess-1"})

	models, err := client.Models(t.Context())
	if err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	if len(models) != 1 || models[0].ID != "kimi-k3" || models[0].ContextLength != 256000 {
		t.Errorf("models = %+v", models)
	}
	header, ok := mu.Load().(http.Header)
	if !ok {
		t.Fatal("リクエストヘッダを取得できませんでした")
	}
	if got := header.Get("x-opencode-session"); got != "sess-1" {
		t.Errorf("x-opencode-session = %q, want sess-1", got)
	}
	if got := header.Get("Authorization"); got != "Bearer oc_sk_test" {
		t.Errorf("Authorization = %q", got)
	}
	if got := header.Get("User-Agent"); got != config.DefaultUserAgent {
		t.Errorf("User-Agent = %q", got)
	}

	// セッションを作らないモデル同期でも取得できる（ヘッダは付けない）。
	sessionless := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:       server.URL,
		ModelsURL:     server.URL + "/v1/models",
		SessionHeader: "x-opencode-session",
	}, provider.Options{})
	if _, err := sessionless.Models(t.Context()); err != nil {
		t.Fatalf("セッション無しのモデル取得に失敗しました: %v", err)
	}
}

// TestModelsRetriesOnServerError はモデル取得でも 5xx を再試行する。
func TestModelsRetriesOnServerError(t *testing.T) {
	var attempts atomic.Int32
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"message":"bad gateway"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"id":"local/model"}]`)
	})
	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL},
		provider.Options{Retry: &provider.RetryPolicy{
			RequestMaxRetries: 1,
			StreamMaxRetries:  0,
			IdleTimeout:       time.Second,
			BaseDelay:         time.Millisecond,
			MaxDelay:          5 * time.Millisecond,
		}})

	models, err := client.Models(t.Context())
	if err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Errorf("試行回数 = %d, want 2", got)
	}
	if len(models) != 1 || models[0].ID != "local/model" {
		t.Errorf("models = %+v", models)
	}
}

// TestModelsRejectsInvalidJSON は JSON でない応答を失敗にする。
func TestModelsRejectsInvalidJSON(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `not json`)
	})
	client := newClient(t, "openai-compatible", config.ProviderConfig{BaseURL: server.URL}, provider.Options{})
	if _, err := client.Models(t.Context()); err == nil {
		t.Fatal("不正な JSON を受理しています")
	}
}

// TestModelsStoreLoadRoundTrip は保存した内容を読み戻せることを確認する。
func TestModelsStoreLoadRoundTrip(t *testing.T) {
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	original := &provider.ModelsFile{
		Version:   1,
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				ModelsURL:    "https://openrouter.ai/api/v1/models",
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model", ContextLength: 200000}},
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
	if loaded.Version != 1 || len(loaded.Providers) != 1 {
		t.Fatalf("loaded = %+v", loaded)
	}
	entry := loaded.Providers["openrouter"]
	if entry.DefaultModel != "alpha/model" || len(entry.Models) != 1 || entry.Models[0].ContextLength != 200000 {
		t.Errorf("entry = %+v", entry)
	}

	// 壊れた JSON は空として扱わず、エラーにする。
	path := filepath.Join(home, provider.ModelsFileName)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatalf("書き込みに失敗しました: %v", err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("壊れた models.json を空として扱っています")
	}
}

// TestModelsStorePricing は models.json の単価をモデル ID で引けることを確認する（R-CST-2）。
func TestModelsStorePricing(t *testing.T) {
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	pricing := provider.Pricing{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}
	file := &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {Models: []provider.Model{
				{ID: "kimi-k3", Pricing: &pricing},
				{ID: "no-pricing"},
			}},
		},
	}
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	got, ok := store.Pricing("opencode-go", "kimi-k3")
	if !ok || got.Input != pricing.Input || got.Output != pricing.Output {
		t.Fatalf("Pricing = %+v, %v", got, ok)
	}
	if _, ok := store.Pricing("opencode-go", "no-pricing"); ok {
		t.Error("単価が無いモデルで ok=true を返しています")
	}
	if _, ok := store.Pricing("opencode-go", "unknown-model"); ok {
		t.Error("一覧に無いモデルで ok=true を返しています")
	}
	if _, ok := store.Pricing("unknown-provider", "kimi-k3"); ok {
		t.Error("一覧に無いプロファイルで ok=true を返しています")
	}
}

// modelsFileJSON はモデル 1 件だけを持つ models.json の内容を返す。
func modelsFileJSON(pricing float64) string {
	return fmt.Sprintf(`{
  "providers": {
    "profile-a": {
      "models": [
        {"id": "model-a", "pricing": {"input": %v, "output": 1}}
      ]
    }
  }
}`, pricing)
}

// TestModelsStorePricingCachesUntilFileChanges は、単価の解決がファイルの更新時刻と
// サイズを目印にキャッシュされ、変更後に再読込されることを固定する。
func TestModelsStorePricingCachesUntilFileChanges(t *testing.T) {
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	path := filepath.Join(home, provider.ModelsFileName)

	original := modelsFileJSON(1.5)
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("models.json の作成に失敗しました: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("models.json の stat に失敗しました: %v", err)
	}
	if got, ok := store.Pricing("profile-a", "model-a"); !ok || got.Input != 1.5 {
		t.Fatalf("Pricing = %+v, %v", got, ok)
	}

	// 同じ長さの内容に差し替え、更新時刻も元へ戻す（外部からの書き換えを装う）。
	// 目印が変わらないため、直前に読んだ内容を使う。
	replaced := strings.Replace(original, "1.5", "7.5", 1)
	if len(replaced) != len(original) {
		t.Fatalf("差し替え後の長さ = %d, want %d", len(replaced), len(original))
	}
	if err := os.WriteFile(path, []byte(replaced), 0o600); err != nil {
		t.Fatalf("models.json の書き換えに失敗しました: %v", err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatalf("更新時刻の復元に失敗しました: %v", err)
	}
	if got, _ := store.Pricing("profile-a", "model-a"); got.Input != 1.5 {
		t.Fatalf("キャッシュを使っていません: input = %v, want 1.5", got.Input)
	}

	// 更新時刻が変われば読み直す。
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatalf("更新時刻の変更に失敗しました: %v", err)
	}
	if got, _ := store.Pricing("profile-a", "model-a"); got.Input != 7.5 {
		t.Fatalf("更新後の input = %v, want 7.5", got.Input)
	}

	// Load の戻り値を書き換えても、次の読み込みは同じファイル内容を返す。
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	loaded.Providers["profile-a"] = provider.ProviderModels{}
	again, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	if len(again.Providers["profile-a"].Models) != 1 {
		t.Fatalf("Load の戻り値がキャッシュと共有されています: %+v", again.Providers["profile-a"])
	}
}

// TestModelsStoreSaveRefreshesCache は、同じ長さの内容を保存しても直後の読み込みが
// 保存内容を返すことを固定する。
func TestModelsStoreSaveRefreshesCache(t *testing.T) {
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	save := func(input float64) {
		t.Helper()
		pricing := &provider.Pricing{Input: input, Output: 1}
		file := &provider.ModelsFile{
			Version: 1,
			Providers: map[string]provider.ProviderModels{
				"profile-a": {Models: []provider.Model{{ID: "model-a", Pricing: pricing}}},
			},
		}
		if err := store.Save(t.Context(), file); err != nil {
			t.Fatalf("Save に失敗しました: %v", err)
		}
	}
	save(1.5)
	if got, _ := store.Pricing("profile-a", "model-a"); got.Input != 1.5 {
		t.Fatalf("input = %v, want 1.5", got.Input)
	}
	save(7.5)
	if got, _ := store.Pricing("profile-a", "model-a"); got.Input != 7.5 {
		t.Fatalf("input = %v, want 7.5", got.Input)
	}
}

// TestModelsStoreConcurrentAccess は、読み込みと保存の並行呼び出しが race しないことを
// 固定する（-race で検出する）。
func TestModelsStoreConcurrentAccess(t *testing.T) {
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	pricing := &provider.Pricing{Input: 1.5, Output: 1}
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"profile-a": {DefaultModel: "model-a", Models: []provider.Model{{ID: "model-a", Pricing: pricing}}},
		},
	}); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}

	var wait sync.WaitGroup
	for worker := range 4 {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			for step := range 10 {
				if worker == 0 {
					file := &provider.ModelsFile{
						Version: 1,
						Providers: map[string]provider.ProviderModels{
							"profile-a": {
								DefaultModel: "model-a",
								Models:       []provider.Model{{ID: "model-a", Pricing: &provider.Pricing{Input: float64(step), Output: 1}}},
							},
						},
					}
					if err := store.Save(t.Context(), file); err != nil {
						t.Errorf("Save に失敗しました: %v", err)
					}
					continue
				}
				if _, ok := store.Pricing("profile-a", "model-a"); !ok {
					t.Error("Pricing が単価を返しませんでした")
				}
				if _, err := store.Load(); err != nil {
					t.Errorf("Load に失敗しました: %v", err)
				}
				if _, ok := store.DefaultModel("profile-a"); !ok {
					t.Error("DefaultModel が既定モデルを返しませんでした")
				}
			}
		}(worker)
	}
	wait.Wait()
}

// TestSyncModelsPreservesDisabledModels はオプション画面で無効にしたモデルを
// 再同期後も無効のまま保つことを確認する。
func TestSyncModelsPreservesDisabledModels(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"alpha/model"},{"id":"beta/model"}]}`)
	})
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "beta/model",
				Models: []provider.Model{
					{ID: "alpha/model", Disabled: true},
					{ID: "beta/model"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	if len(result.Models) != 2 {
		t.Fatalf("models = %+v", result.Models)
	}
	if !result.Models[0].Disabled {
		t.Error("無効にしたモデルが再同期で有効に戻っています")
	}
	if result.Models[1].Disabled {
		t.Error("有効なモデルが無効になっています")
	}
	if result.DefaultModel != "beta/model" {
		t.Errorf("DefaultModel = %q, want beta/model", result.DefaultModel)
	}
}

// TestModelsStoreContextLength は models.json の文脈長をモデル ID で引けることを確認する。
//
// context_length を優先し、無ければ context_window を使い、どちらも無ければ ok=false。
func TestModelsStoreContextLength(t *testing.T) {
	store := provider.NewModelsStore(t.TempDir())
	file := &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {Models: []provider.Model{
				{ID: "with-length", ContextLength: 200000},
				{ID: "with-window", ContextWindow: 128000},
				{ID: "both", ContextLength: 200000, ContextWindow: 100000},
				{ID: "none"},
			}},
		},
	}
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	tests := []struct {
		model  string
		want   int
		wantOK bool
	}{
		{model: "with-length", want: 200000, wantOK: true},
		{model: "with-window", want: 128000, wantOK: true},
		{model: "both", want: 200000, wantOK: true},
		{model: "none", wantOK: false},
		{model: "unknown", wantOK: false},
	}
	for _, test := range tests {
		got, ok := store.ContextLength("opencode-go", test.model)
		if got != test.want || ok != test.wantOK {
			t.Errorf("ContextLength(%q) = %d, %v, want %d, %v", test.model, got, ok, test.want, test.wantOK)
		}
	}
	if _, ok := store.ContextLength("unknown-provider", "with-length"); ok {
		t.Error("一覧に無いプロファイルで ok=true を返しています")
	}
}

// TestParseModelsReasoning は両プロバイダの推論対応情報を読み取ることを確認する。
func TestParseModelsReasoning(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"subq-savant-1.4-free","capabilities":{"reasoning":{"supported":true,"effort":["low","high","max"]}}},
			{"id":"embed","capabilities":{"reasoning":{"supported":false}}},
			{"id":"toggle-only","capabilities":{"reasoning":{"supported":true,"toggle":true}}},
			{"id":"openrouter-model","reasoning":{"supported_efforts":["max","xhigh","high","low","none"],"default_effort":"high"}},
			{"id":"openrouter-unknown","reasoning":{"mandatory":true}},
			{"id":"no-fields"}
		]}`)
	})
	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	models, err := client.Models(t.Context())
	if err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	byID := map[string]provider.Model{}
	for _, model := range models {
		byID[model.ID] = model
	}
	tests := []struct {
		id        string
		supported *bool
		efforts   string
	}{
		{id: "subq-savant-1.4-free", supported: new(true), efforts: "low,high,max"},
		{id: "embed", supported: new(false), efforts: ""},
		{id: "toggle-only", supported: new(true), efforts: ""},
		{id: "openrouter-model", supported: new(true), efforts: "max,xhigh,high,low,none"},
		{id: "openrouter-unknown", supported: nil, efforts: ""},
		{id: "no-fields", supported: nil, efforts: ""},
	}
	for _, tt := range tests {
		model := byID[tt.id]
		if tt.supported == nil {
			if model.ReasoningSupported != nil {
				t.Errorf("%s: ReasoningSupported = %v, want nil", tt.id, *model.ReasoningSupported)
			}
		} else if model.ReasoningSupported == nil || *model.ReasoningSupported != *tt.supported {
			t.Errorf("%s: ReasoningSupported = %v, want %v", tt.id, model.ReasoningSupported, *tt.supported)
		}
		if got := strings.Join(model.ReasoningEfforts, ","); got != tt.efforts {
			t.Errorf("%s: ReasoningEfforts = %q, want %q", tt.id, got, tt.efforts)
		}
	}
}

func TestParseModelsVision(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"openrouter-vision","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]}},
			{"id":"openrouter-text-only","architecture":{"input_modalities":["text"],"output_modalities":["text"]}},
			{"id":"opencode-vision","capabilities":{"vision":{"supported":true}}},
			{"id":"opencode-no-vision","capabilities":{"vision":{"supported":false}}},
			{"id":"generic-supported","supported_modalities":["text","image"]},
			{"id":"generic-input","input_modalities":["text"]},
			{"id":"modalities-output-only","modalities":["text","image"]},
			{"id":"no-fields"}
		]}`)
	})
	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	models, err := client.Models(t.Context())
	if err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	byID := map[string]provider.Model{}
	for _, model := range models {
		byID[model.ID] = model
	}
	tests := []struct {
		id        string
		supported *bool
	}{
		{id: "openrouter-vision", supported: new(true)},
		{id: "openrouter-text-only", supported: new(false)},
		{id: "opencode-vision", supported: new(true)},
		{id: "opencode-no-vision", supported: new(false)},
		{id: "generic-supported", supported: new(true)},
		{id: "generic-input", supported: new(false)},
		// 単体の modalities は入力とは限らない（出力を意味する場合もある）ため
		// 判定に使わず、不明として扱う。
		{id: "modalities-output-only", supported: nil},
		{id: "no-fields", supported: nil},
	}
	for _, tt := range tests {
		model := byID[tt.id]
		if tt.supported == nil {
			if model.VisionSupported != nil {
				t.Errorf("%s: VisionSupported = %v, want nil", tt.id, *model.VisionSupported)
			}
			continue
		}
		if model.VisionSupported == nil || *model.VisionSupported != *tt.supported {
			t.Errorf("%s: VisionSupported = %v, want %v", tt.id, model.VisionSupported, *tt.supported)
		}
	}
}

// TestSyncModelsSavesVision はモデル一覧同期が vision 対応を models.json へ保存することを確認する（R-PRV-13）。
func TestSyncModelsSavesVision(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"vision/model","name":"Vision Model","architecture":{"input_modalities":["text","image"]}},
			{"id":"text/model","name":"Text Model","architecture":{"input_modalities":["text"]}},
			{"id":"unknown/model","name":"Unknown Model"}
		]}`)
	})
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	client := newClient(t, "openrouter", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	if _, err := client.SyncModels(t.Context(), store); err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load に失敗しました: %v", err)
	}
	models := loaded.Providers["openrouter"].Models
	byID := map[string]provider.Model{}
	for _, model := range models {
		byID[model.ID] = model
	}
	if v := byID["vision/model"].VisionSupported; v == nil || !*v {
		t.Errorf("vision/model の VisionSupported = %v, want true", v)
	}
	if v := byID["text/model"].VisionSupported; v == nil || *v {
		t.Errorf("text/model の VisionSupported = %v, want false", v)
	}
	if v := byID["unknown/model"].VisionSupported; v != nil {
		t.Errorf("unknown/model の VisionSupported = %v, want nil（不明）", *v)
	}
	// VisionAllowed でゲート判定できること。
	visionModel := byID["vision/model"]
	textModel := byID["text/model"]
	unknownModel := byID["unknown/model"]
	if !visionModel.VisionAllowed() {
		t.Error("vision/model は VisionAllowed=true が必要です")
	}
	if textModel.VisionAllowed() {
		t.Error("text/model は VisionAllowed=false が必要です")
	}
	if !unknownModel.VisionAllowed() {
		t.Error("unknown/model は不明なので VisionAllowed=true が必要です")
	}
}

func TestParseModelsProtocol(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"subq-savant-1.4-free","recommended_api":"responses","api":{"responses":{"base_url":"https://example.test/v1"}}},
			{"id":"deepseek-v4.1-flash","recommended_api":"chat-completions","api":{"chat-completions":{"base_url":"https://example.test/v1"}}},
			{"id":"qwen3.8-max","recommended_api":"messages","api":{"messages":{"base_url":"https://example.test/anthropic/v1"}}},
			{"id":"text-embedding-3-small","recommended_api":"embeddings","api":{"embeddings":{"base_url":"https://example.test/v1"}}},
			{"id":"no-fields"},
			{"id":"recommended-only","recommended_api":"responses"},
			{"id":"api-single","api":{"responses":{"base_url":"https://example.test/v1"}}},
			{"id":"api-both","api":{"responses":{"base_url":"https://example.test/v1"},"chat-completions":{"base_url":"https://example.test/v1"}}},
			{"id":"api-multiple-unsupported","api":{"systemone":{"base_url":"https://example.test/v1"},"embeddings":{"base_url":"https://example.test/v1"}}},
			{"id":"recommended-mismatch","recommended_api":"responses","api":{"chat-completions":{"base_url":"https://example.test/v1"}}},
			{"id":"api-responses-priority","api":{"messages":{"base_url":"https://example.test/anthropic/v1"},"responses":{"base_url":"https://example.test/v1"}}},
			{"id":"api-string","recommended_api":"responses","api":"not-an-object"}
		]}`)
	})
	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	models, err := client.Models(t.Context())
	if err != nil {
		t.Fatalf("Models に失敗しました: %v", err)
	}
	byID := map[string]string{}
	for _, model := range models {
		byID[model.ID] = model.Protocol
	}
	tests := []struct {
		id   string
		want string
	}{
		{"subq-savant-1.4-free", "openai-responses"},   // A88
		{"deepseek-v4.1-flash", "openai-chat"},         // A89
		{"qwen3.8-max", "messages"},                    // A89: 対応外は保持する
		{"text-embedding-3-small", "embeddings"},       // A89
		{"no-fields", ""},                              // A90: フィールド無しは空（フォールバック）
		{"recommended-only", "openai-responses"},       // api 無しでも recommended を採用
		{"api-single", "openai-responses"},             // api 単一キー
		{"api-both", "openai-chat"},                    // 複数 API は chat-completions を優先
		{"api-multiple-unsupported", "embeddings"},     // 対応外のみ複数 → ソート順で最初のキー
		{"recommended-mismatch", "openai-chat"},        // api に無い recommended は採用しない
		{"api-responses-priority", "openai-responses"}, // chat 無し複数 API は responses を優先（段階4）
		{"api-string", "openai-responses"},             // api が文字列なら recommended を無条件採用
	}
	for _, test := range tests {
		got, present := byID[test.id]
		if !present {
			t.Errorf("モデル %q が取得できていません", test.id)
			continue
		}
		if got != test.want {
			t.Errorf("Protocol[%q] = %q, want %q", test.id, got, test.want)
		}
	}

	// 同期後に protocol が models.json へ保存されること（A88 の保存側）。
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	for _, model := range result.Models {
		if model.ID == "subq-savant-1.4-free" && model.Protocol != "openai-responses" {
			t.Errorf("同期結果の savant protocol = %q, want openai-responses", model.Protocol)
		}
	}
	entry, ok := store.Entry("opencode-go")
	if !ok {
		t.Fatal("同期後に Entry がありません")
	}
	found := false
	for _, model := range entry.Models {
		if model.ID == "subq-savant-1.4-free" {
			found = true
			if model.Protocol != "openai-responses" {
				t.Errorf("保存された savant protocol = %q, want openai-responses", model.Protocol)
			}
		}
	}
	if !found {
		t.Error("保存された一覧に savant がありません")
	}
}

// TestSyncModelsPreservesProtocol は Disabled 引継ぎ後も新しい一覧の protocol が残ることを確認する（A90）。
func TestSyncModelsPreservesProtocol(t *testing.T) {
	server, _ := modelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"alpha/model","recommended_api":"responses","api":{"responses":{"base_url":"https://example.test/v1"}}},
			{"id":"beta/model","recommended_api":"chat-completions","api":{"chat-completions":{"base_url":"https://example.test/v1"}}}
		]}`)
	})
	home := t.TempDir()
	store := provider.NewModelsStore(home)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {
				Models: []provider.Model{
					{ID: "alpha/model", Disabled: true},
					{ID: "beta/model"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	client := newClient(t, "opencode-go", config.ProviderConfig{
		BaseURL:   server.URL,
		ModelsURL: server.URL + "/models",
	}, provider.Options{})
	result, err := client.SyncModels(t.Context(), store)
	if err != nil {
		t.Fatalf("SyncModels に失敗しました: %v", err)
	}
	byID := map[string]provider.Model{}
	for _, model := range result.Models {
		byID[model.ID] = model
	}
	if alpha := byID["alpha/model"]; !alpha.Disabled || alpha.Protocol != "openai-responses" {
		t.Errorf("alpha = %+v, want Disabled=true protocol=openai-responses", alpha)
	}
	if beta := byID["beta/model"]; beta.Disabled || beta.Protocol != "openai-chat" {
		t.Errorf("beta = %+v, want Disabled=false protocol=openai-chat", beta)
	}
	entry, ok := store.Entry("opencode-go")
	if !ok {
		t.Fatal("同期後に Entry がありません")
	}
	for _, model := range entry.Models {
		if model.ID == "alpha/model" && model.Protocol != "openai-responses" {
			t.Errorf("保存された alpha protocol = %q, want openai-responses", model.Protocol)
		}
	}
}

// TestModelsStoreModelProtocols はストアから protocol 一覧を取ることを確認する（A95 の基盤）。
func TestModelsStoreModelProtocols(t *testing.T) {
	store := provider.NewModelsStore(t.TempDir())
	if got := store.ModelProtocols("opencode-go"); got != nil {
		t.Errorf("未登録プロファイル = %v, want nil", got)
	}
	// nil ストアでも panics しない。
	var nilStore *provider.ModelsStore
	if got := nilStore.ModelProtocols("opencode-go"); got != nil {
		t.Errorf("nil ストア = %v, want nil", got)
	}
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {Models: []provider.Model{
				{ID: "resp-model", Protocol: "openai-responses"},
				{ID: "chat-model"},
				{ID: "msg-model", Protocol: "messages"},
			}},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	got := store.ModelProtocols("opencode-go")
	if len(got) != 2 {
		t.Fatalf("ModelProtocols = %v, want 2 件", got)
	}
	if got["resp-model"] != "openai-responses" || got["msg-model"] != "messages" {
		t.Errorf("ModelProtocols = %v", got)
	}
}

// TestFetchModelsMissingAPIKeyHint は、API キー未設定の 401 / 403 にだけ
// 設定案内のヒントが付くことを固定する。
func TestFetchModelsMissingAPIKeyHint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":403,"message":"Method doesn't allow unregistered callers."}}`)
	}))
	defer server.Close()

	const hint = "API キーが未設定のため取得できませんでした"

	// API キーなし → ヒントが付く
	noKeyClient := newClient(t, "gemini", config.ProviderConfig{
		Protocol: "gemini",
		BaseURL:  server.URL + "/v1beta",
	}, provider.Options{})
	if _, err := noKeyClient.Models(t.Context()); err == nil {
		t.Fatal("Models が成功しました。エラーを期待していました")
	} else if !strings.Contains(err.Error(), hint) {
		t.Errorf("API キー未設定のヒントを期待しましたが %q でした", err.Error())
	}

	// API キーあり → ヒントは付かない
	withKeyClient := newClient(t, "gemini", config.ProviderConfig{
		Protocol: "gemini",
		BaseURL:  server.URL + "/v1beta",
		APIKey:   "some-key",
	}, provider.Options{})
	if _, err := withKeyClient.Models(t.Context()); err == nil {
		t.Fatal("Models が成功しました。エラーを期待していました")
	} else if strings.Contains(err.Error(), hint) {
		t.Errorf("API キー設定済みなのにヒントが付きました: %q", err.Error())
	}
}
