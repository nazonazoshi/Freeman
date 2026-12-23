package chat_test

import (
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
)

// TestUpdateSessionSettings はモデルと Thinking Level の更新を確認する。
func TestUpdateSessionSettings(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {
				DefaultModel: "alpha",
				Models: []provider.Model{
					{ID: "alpha"},
					{ID: "beta"},
					{ID: "gamma", Disabled: true},
				},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	sess := f.createSession("alpha")
	options := f.service.SessionModelOptions(sess.Provider(), sess.Model())
	betaIndex := -1
	for _, option := range options {
		if option.Provider == "fake" && option.Model.ID == "beta" {
			betaIndex = option.Index
		}
	}
	if betaIndex < 0 {
		t.Fatalf("beta の選択肢がありません: %+v", options)
	}

	id, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), betaIndex, "low")
	if err != nil {
		t.Fatalf("UpdateSessionSettings に失敗しました: %v", err)
	}
	reopened, err := f.sessions.Open(t.Context(), id)
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if reopened.Model() != "beta" {
		t.Errorf("model = %q, want beta", reopened.Model())
	}
	if effort := f.service.SessionReasoningEffort(reopened); effort != "low" {
		t.Errorf("reasoning_effort = %q, want low", effort)
	}

	enabled := f.service.SessionModels()
	if len(enabled) != 2 || enabled[0].Model.ID != "alpha" || enabled[1].Model.ID != "beta" {
		t.Errorf("SessionModels = %+v", enabled)
	}

	// 無効化されたモデルは選択肢に無い。
	for _, option := range enabled {
		if option.Model.ID == "gamma" {
			t.Fatal("無効化されたモデルが選択肢に含まれました")
		}
	}
	// 不正な Thinking Level は拒否する。
	if _, err := f.service.UpdateSessionSettings(t.Context(), id, betaIndex, "ultra"); err == nil {
		t.Fatal("不正な Thinking Level を受理しました")
	}
	// auto は受け付ける。
	if _, err := f.service.UpdateSessionSettings(t.Context(), id, betaIndex, "auto"); err != nil {
		t.Fatalf("auto を拒否しました: %v", err)
	}
}

// TestUpdateSessionSettingsFiltersReasoning はモデルが対応していない Thinking Level を拒否することを確認する。
func TestUpdateSessionSettingsFiltersReasoning(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	supported := true
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {
				DefaultModel: "subq",
				Models: []provider.Model{
					{ID: "subq", ReasoningSupported: &supported, ReasoningEfforts: []string{"low", "high", "max"}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	sess := f.createSession("subq")
	options := f.service.SessionModelOptions(sess.Provider(), sess.Model())
	subqIndex := -1
	for _, option := range options {
		if option.Provider == "fake" && option.Model.ID == "subq" {
			subqIndex = option.Index
		}
	}
	if subqIndex < 0 {
		t.Fatalf("subq の選択肢がありません: %+v", options)
	}
	// 対応していない medium は拒否する。
	if _, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), subqIndex, "medium"); err == nil {
		t.Fatal("対応していない Thinking Level を受理しました")
	}
	// 対応している max は受理する。
	if _, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), subqIndex, "max"); err != nil {
		t.Fatalf("対応している Thinking Level を拒否しました: %v", err)
	}
	// auto は常に受理する。
	if _, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), subqIndex, "auto"); err != nil {
		t.Fatalf("auto を拒否しました: %v", err)
	}
	// off（旧値互換）も受理する。
	if _, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), subqIndex, "off"); err != nil {
		t.Fatalf("off を拒否しました: %v", err)
	}
}

// TestUpdateSessionSettingsSwitchesProvider は別プロファイルのモデルへ切り替えられることを確認する。
func TestUpdateSessionSettingsSwitchesProvider(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	f.cfg.Providers["other"] = config.ProviderConfig{
		Protocol:  "openai-chat",
		BaseURL:   "http://127.0.0.1:1",
		APIKey:    "secret-key-2",
		UserAgent: "freeman/test",
	}
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {
				DefaultModel: "alpha",
				Models:       []provider.Model{{ID: "alpha"}},
			},
			"other": {
				DefaultModel: "gamma",
				Models:       []provider.Model{{ID: "gamma"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	sess := f.createSession("alpha")
	options := f.service.SessionModelOptions(sess.Provider(), sess.Model())
	gammaIndex := -1
	for _, option := range options {
		if option.Provider == "other" && option.Model.ID == "gamma" {
			gammaIndex = option.Index
		}
	}
	if gammaIndex < 0 {
		t.Fatalf("別プロバイダの選択肢がありません: %+v", options)
	}
	id, err := f.service.UpdateSessionSettings(t.Context(), sess.ID(), gammaIndex, "low")
	if err != nil {
		t.Fatalf("UpdateSessionSettings に失敗しました: %v", err)
	}
	reopened, err := f.sessions.Open(t.Context(), id)
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if reopened.Provider() != "other" || reopened.Model() != "gamma" {
		t.Errorf("provider/model = %q/%q, want other/gamma", reopened.Provider(), reopened.Model())
	}
}

// TestSessionModelOptionsIndexUnique は「現在のモデル」を先頭に足しても
// Index が重複しないこと（画面の選択肢のキー重複で描画が壊れる回帰）を確認する。
func TestSessionModelOptionsIndexUnique(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {
				DefaultModel: "alpha",
				Models:       []provider.Model{{ID: "alpha"}, {ID: "beta"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
	// 使用対象に無いモデルを渡すと先頭に「現在のモデル」が足される。
	options := f.service.SessionModelOptions("fake", "missing")
	if len(options) != 3 {
		t.Fatalf("選択肢の数 = %d, want 3: %+v", len(options), options)
	}
	if options[0].Model.ID != "missing" || options[0].Model.Name != "現在のモデル" {
		t.Errorf("先頭 = %+v, want 現在のモデル", options[0])
	}
	seen := map[int]bool{}
	for _, option := range options {
		if seen[option.Index] {
			t.Fatalf("Index が重複しています: %+v", options)
		}
		seen[option.Index] = true
	}
	for i, option := range options {
		if option.Index != i {
			t.Errorf("options[%d].Index = %d, want %d", i, option.Index, i)
		}
	}
}
