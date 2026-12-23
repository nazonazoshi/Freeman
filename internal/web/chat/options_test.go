package chat_test

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
)

// TestSetProviderAPIKeyEncryptsConfig は API キーが平文で config.json に残らないことを確認する。
func TestSetProviderAPIKeyEncryptsConfig(t *testing.T) {
	f := newFixture(t, 0)
	const apiKey = "sk-live-secret"

	if err := f.service.SetProviderAPIKey(t.Context(), "openrouter", apiKey); err != nil {
		t.Fatalf("SetProviderAPIKey に失敗しました: %v", err)
	}
	// API キーは config テーブルへ暗号文で保存される（config.json には平文も暗号文も書かない）。
	data, err := os.ReadFile(f.cfg.ConfigPath)
	if err != nil {
		t.Fatalf("config.json の読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), apiKey) {
		t.Error("config.json に API キーが平文で保存されています")
	}
	encrypted, ok, err := f.repos.Config.Get(t.Context(), config.KeyAPIKeyPrefix+"openrouter")
	if err != nil {
		t.Fatalf("config テーブルの読み込みに失敗しました: %v", err)
	}
	if !ok || !strings.HasPrefix(encrypted, "enc:v1:") {
		t.Errorf("config テーブルに暗号文がありません: %q", encrypted)
	}
	if strings.Contains(encrypted, apiKey) {
		t.Error("config テーブルに API キーが平文で保存されています")
	}
	if got := f.cfg.Providers["openrouter"].APIKey; got != apiKey {
		t.Errorf("メモリ上の api_key = %q, want %q", got, apiKey)
	}

	// 再起動相当: ファイルを読み直して DB の値を重ねる。
	reloaded, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の再読み込みに失敗しました: %v", err)
	}
	if err := reloaded.ApplyAppConfig(t.Context(), f.repos.Config); err != nil {
		t.Fatalf("DB の設定の読み込みに失敗しました: %v", err)
	}
	if got := reloaded.Providers["openrouter"].APIKey; got != apiKey {
		t.Errorf("再読み込みした api_key = %q, want %q", got, apiKey)
	}

	// 空文字で削除できる。
	if err := f.service.SetProviderAPIKey(t.Context(), "openrouter", ""); err != nil {
		t.Fatalf("API キーの削除に失敗しました: %v", err)
	}
	if got := f.cfg.Providers["openrouter"].APIKey; got != "" {
		t.Errorf("削除後の api_key = %q, want 空", got)
	}
}

// TestSaveModelSelection は使用するモデルを models.json へ保存することを確認する。
//
// 既定モデルが使用対象から外れたら、先頭の使用モデルへ切り替える。
func TestSaveModelSelection(t *testing.T) {
	f := newFixture(t, 0)
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model"}, {ID: "beta/model"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	if err := f.service.SaveModelSelection(t.Context(), "openrouter", []string{"beta/model"}); err != nil {
		t.Fatalf("SaveModelSelection に失敗しました: %v", err)
	}
	file, err := f.models.Load()
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	entry := file.Providers["openrouter"]
	if entry.DefaultModel != "beta/model" {
		t.Errorf("default_model = %q, want beta/model", entry.DefaultModel)
	}
	if !entry.Models[0].Disabled {
		t.Error("alpha/model が無効になっていません")
	}
	if entry.Models[1].Disabled {
		t.Error("beta/model が無効になっています")
	}

	found := false
	for _, candidate := range f.service.Profiles() {
		if candidate.Name != "openrouter" {
			continue
		}
		found = true
		if got := candidate.EnabledModels(); len(got) != 1 || got[0].ID != "beta/model" {
			t.Errorf("EnabledModels = %+v", got)
		}
	}
	if !found {
		t.Fatal("Profiles に openrouter がありません")
	}

	// 使用するモデルが空なら、そのプロファイルのモデル一覧ごと削除する。
	if err := f.service.SaveModelSelection(t.Context(), "openrouter", nil); err != nil {
		t.Fatalf("SaveModelSelection(全解除) に失敗しました: %v", err)
	}
	file, err = f.models.Load()
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	if _, ok := file.Providers["openrouter"]; ok {
		t.Error("全解除したのに openrouter のモデル一覧が残っています")
	}
	for _, candidate := range f.service.Profiles() {
		if candidate.Name != "openrouter" {
			continue
		}
		if candidate.Configured || len(candidate.Models) != 0 {
			t.Errorf("全解除後もモデルが残っています: %+v", candidate)
		}
	}

	// 一覧が無くなった状態での保存は「未取得」の検証エラー。
	if err := f.service.SaveModelSelection(t.Context(), "openrouter", nil); err == nil {
		t.Fatal("モデル一覧が無いのに保存できました")
	}
}

// TestSaveDefaultSelection は既定のプロファイル・モデルが1組だけ保存されることを確認する。
func TestSaveDefaultSelection(t *testing.T) {
	f := newFixture(t, 0)
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {DefaultModel: "alpha/model", Models: []provider.Model{{ID: "alpha/model"}}},
			"openrouter":  {DefaultModel: "beta/model", Models: []provider.Model{{ID: "beta/model"}}},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	selection := f.service.DefaultSelection()
	if selection.Provider != "opencode-go" || selection.Model != "alpha/model" {
		t.Fatalf("初期の既定 = %s / %s", selection.Provider, selection.Model)
	}
	var target int
	for _, option := range selection.Options {
		if option.Provider == "openrouter" && option.ID == "beta/model" {
			target = option.Index
		}
	}

	if err := f.service.SaveDefaultSelection(t.Context(), target); err != nil {
		t.Fatalf("SaveDefaultSelection に失敗しました: %v", err)
	}
	selection = f.service.DefaultSelection()
	if selection.Provider != "openrouter" || selection.Model != "beta/model" {
		t.Errorf("保存後の既定 = %s / %s, want openrouter / beta/model", selection.Provider, selection.Model)
	}
	reloaded, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の再読み込みに失敗しました: %v", err)
	}
	if err := reloaded.ApplyAppConfig(t.Context(), f.repos.Config); err != nil {
		t.Fatalf("DB の設定の読み込みに失敗しました: %v", err)
	}
	if reloaded.DefaultProvider != "openrouter" {
		t.Errorf("default_provider = %q, want openrouter", reloaded.DefaultProvider)
	}

	// 範囲外の添字は検証エラー。
	if err := f.service.SaveDefaultSelection(t.Context(), len(selection.Options)); err == nil {
		t.Fatal("範囲外の添字で保存できました")
	}
}

// TestSetSystemPromptAppend は R-PRM-6 の保存・前後空白の除去・削除・上限を確認する。
func TestSetSystemPromptAppend(t *testing.T) {
	f := newFixture(t, 0)

	// ブラウザの textarea は CRLF を送る。前後の空白は落として LF に揃える。
	if err := f.service.SetSystemPromptAppend(t.Context(), "  回答は日本語で行う。\r\n次はテスト。\r\n"); err != nil {
		t.Fatalf("SetSystemPromptAppend に失敗しました: %v", err)
	}
	if got := f.service.SystemPromptAppend(); got != "回答は日本語で行う。\n次はテスト。" {
		t.Errorf("SystemPromptAppend = %q", got)
	}
	reloaded, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の再読み込みに失敗しました: %v", err)
	}
	if err := reloaded.ApplyAppConfig(t.Context(), f.repos.Config); err != nil {
		t.Fatalf("DB の設定の読み込みに失敗しました: %v", err)
	}
	if got := reloaded.Agent.SystemPromptAppend; got != "回答は日本語で行う。\n次はテスト。" {
		t.Errorf("再読み込みした system_prompt_append = %q", got)
	}

	// 上限を超える追記は拒否し、既存の値を保つ。
	if err := f.service.SetSystemPromptAppend(t.Context(), strings.Repeat("あ", 20001)); err == nil {
		t.Fatal("上限を超える追記が拒否されていません")
	}
	if got := f.service.SystemPromptAppend(); got != "回答は日本語で行う。\n次はテスト。" {
		t.Errorf("拒否後の SystemPromptAppend = %q", got)
	}

	// 空文字で削除できる。
	if err := f.service.SetSystemPromptAppend(t.Context(), ""); err != nil {
		t.Fatalf("追記の削除に失敗しました: %v", err)
	}
	if got := f.service.SystemPromptAppend(); got != "" {
		t.Errorf("削除後の SystemPromptAppend = %q, want 空", got)
	}
}
