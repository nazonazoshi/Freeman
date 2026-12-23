package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
)

// subagentPresetModels は選択肢を作るためのモデル一覧を models.json へ保存する。
//
// alpha/model は low のみ対応にし、モデル非対応レベルの保存拒否を検証できるようにする。
func subagentPresetModels(t *testing.T, cfg *config.Config) {
	t.Helper()
	supported := true
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "alpha/model",
				Models: []provider.Model{
					{ID: "alpha/model", ReasoningSupported: &supported, ReasoningEfforts: []string{"low"}},
					{ID: "beta/model"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
}

// reloadConfig は config.json を読み直して config テーブルの値を重ねる（再起動相当）。
// cfg は呼び出し側で newTestConfig の戻り値を渡すこと。
func reloadConfig(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	return reloadConfigWithDB(t, cfg)
}

// disableSubagentPresetModels は models.json の全モデルを無効にし、選択肢が空になる状態にする。
func disableSubagentPresetModels(t *testing.T, cfg *config.Config) {
	t.Helper()
	store := newDBModelsStore(t, cfg)
	file, err := store.Load()
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	if len(file.Providers) == 0 {
		t.Fatal("無効にするモデルがありません")
	}
	for name, entry := range file.Providers {
		for index := range entry.Models {
			entry.Models[index].Disabled = true
		}
		file.Providers[name] = entry
	}
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
}

// assertSubagentShell は応答が Svelte 画面の shell（root + initial-data）であることを確認する。
// 画面本体（form や行）は Svelte 側が描くため、shell には残っていないこと。
func assertSubagentShell(t *testing.T, page string) {
	t.Helper()
	for _, want := range []string{
		`id="options-subagent-root"`,
		`<script type="application/json" id="initial-data">`,
		"assets/options-subagent.js",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	if strings.Contains(page, "assets/options.js") {
		t.Error("shell が options.js を読んでいます（Svelte へ移したはず）")
	}
	if strings.Contains(page, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
}

type subagentPresetJSON struct {
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Description     string `json:"description"`
}

// postPresets はプリセット一覧を JSON API で送る。
func (b *browser) postPresets(presets []subagentPresetJSON) (*http.Response, string) {
	b.t.Helper()
	resp, body := b.postJSON("/options/subagent", map[string]any{"presets": presets})
	return resp, string(body)
}

// TestSubagentPresetOptions はオプション画面のサブエージェントタブでプリセットを
// 表示・保存でき、検証エラー時に 422 JSON を返すことを確認する（A70b / R-SUB-22a）。
func TestSubagentPresetOptions(t *testing.T) {
	cfg := newTestConfig(t)
	subagentPresetModels(t, cfg)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	// GET: shell と initial-data（選択肢の groups を含む）が出る。画面本体は Svelte が描く。
	status, page := b.get("/options/subagent")
	if status != http.StatusOK {
		t.Fatalf("GET /options/subagent のステータス = %d, want 200", status)
	}
	for _, want := range []string{"Freeman - サブエージェントの設定", `"groups":`, `"provider":"openrouter"`, `"model":"alpha/model"`, `"reasoning_levels":["auto","low"]`} {
		if !strings.Contains(page, want) {
			t.Errorf("サブエージェントの画面に %q がありません", want)
		}
	}
	assertSubagentShell(t, page)

	// POST: 一覧全体を JSON で 1 回保存する。provider + model を直接指定する。
	resp, respBody := b.postPresets([]subagentPresetJSON{
		{Name: "上位サブ", Provider: "openrouter", Model: "alpha/model", Description: "高性能。難しい実装判断用。"},
		{Name: "下位サブ", Provider: "openrouter", Model: "beta/model", Description: "安くて速い。単純な調査用。"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("プリセット保存のステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(respBody, "サブエージェントのプリセットを保存しました。") {
		t.Errorf("保存応答 JSON に notice がありません: %s", respBody)
	}

	saved := reloadConfig(t, cfg).Subagent.Presets
	if len(saved) != 2 {
		t.Fatalf("保存したプリセット数 = %d, want 2", len(saved))
	}
	if saved[0].Name != "上位サブ" || saved[0].Provider != "openrouter" || saved[0].Model != "alpha/model" {
		t.Errorf("1 件目のプリセット = %+v", saved[0])
	}
	if saved[1].Model != "beta/model" || saved[1].Description != "安くて速い。単純な調査用。" {
		t.Errorf("2 件目のプリセット = %+v", saved[1])
	}

	// GET (HTML + JSON): 保存した内容が載る。
	_, page = b.get("/options/subagent")
	for _, want := range []string{`"name":"上位サブ"`, `"description":"高性能。難しい実装判断用。"`, `"provider":"openrouter"`, `"model":"beta/model"`, `"index":1`} {
		if !strings.Contains(page, want) {
			t.Errorf("保存後の画面に %q がありません", want)
		}
	}
	assertSubagentShell(t, page)
	status, jsonBody := b.getJSON("/options/subagent")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"name":"上位サブ"`) {
		t.Errorf("GET JSON /options/subagent = %d %s", status, jsonBody)
	}

	// 重複名は 422 JSON エラー。config.json は変わらない。
	resp, errBody := b.postPresets([]subagentPresetJSON{
		{Name: "重複サブ", Provider: "openrouter", Model: "alpha/model", Description: "1 件目の説明。"},
		{Name: "重複サブ", Provider: "openrouter", Model: "beta/model", Description: "2 件目の説明。"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("重複名のステータス = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(errBody, "重複") {
		t.Errorf("重複エラーがありません: %s", errBody)
	}
	if presets := reloadConfig(t, cfg).Subagent.Presets; len(presets) != 2 || presets[0].Name != "上位サブ" {
		t.Errorf("検証エラーで config.json が変わりました: %+v", presets)
	}

	// 用途説明が空の行はエラー。
	resp, errBody = b.postPresets([]subagentPresetJSON{
		{Name: "説明なし", Provider: "openrouter", Model: "alpha/model", Description: ""},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("説明が空のステータス = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(errBody, "description が空") {
		t.Errorf("説明が空のエラーがありません: %s", errBody)
	}

	// 有効一覧に無いモデルはエラー。
	resp, errBody = b.postPresets([]subagentPresetJSON{
		{Name: "存在しない", Provider: "openrouter", Model: "unknown/model", Description: "説明。"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("未知モデルのステータス = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(errBody, "モデルを選択してください") {
		t.Errorf("モデル未選択のエラーがありません: %s", errBody)
	}

	// 完全に空の行は無視する。
	resp, _ = b.postPresets([]subagentPresetJSON{
		{},
		{Name: "空行を無視", Provider: "openrouter", Model: "alpha/model", Description: "空行の後ろの説明。"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("空行を含む保存のステータス = %d, want 200", resp.StatusCode)
	}
	presets := reloadConfig(t, cfg).Subagent.Presets
	if len(presets) != 1 || presets[0].Name != "空行を無視" {
		t.Errorf("空行を含む保存の結果 = %+v", presets)
	}

	// Thinking Level はプリセットごとに保存される。空は親を引き継ぐ。
	resp, _ = b.postPresets([]subagentPresetJSON{
		{Name: "深いサブ", Provider: "openrouter", Model: "alpha/model", ReasoningEffort: "low", Description: "深く考えさせる。"},
		{Name: "浅いサブ", Provider: "openrouter", Model: "beta/model", Description: "親と同じ思考量。"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Thinking Level 付きプリセット保存のステータス = %d, want 200", resp.StatusCode)
	}
	presets = reloadConfig(t, cfg).Subagent.Presets
	if len(presets) != 2 || presets[0].ReasoningEffort != "low" || presets[1].ReasoningEffort != "" {
		t.Errorf("Thinking Level 付きプリセット = %+v", presets)
	}
	_, page = b.get("/options/subagent")
	if !strings.Contains(page, `"reasoning_effort":"low"`) || !strings.Contains(page, `"reasoning_levels":["auto","low"]`) {
		t.Errorf("保存後の Thinking Level が画面へ戻っていません")
	}

	// モデル非対応の Thinking Level は保存時に弾く。
	resp, errBody = b.postPresets([]subagentPresetJSON{
		{Name: "非対応サブ", Provider: "openrouter", Model: "alpha/model", ReasoningEffort: "high", Description: "説明。"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("モデル非対応 Thinking Level 保存のステータス = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(errBody, "Thinking Level は選択したモデルでは使えません") {
		t.Errorf("モデル非対応のエラーがありません: %s", errBody)
	}

	// 不正な Thinking Level は弾く。
	resp, errBody = b.postPresets([]subagentPresetJSON{
		{Name: "不正サブ", Provider: "openrouter", Model: "alpha/model", ReasoningEffort: "bogus", Description: "説明。"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("不正 Thinking Level 保存のステータス = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(errBody, "Thinking Level が不正です") {
		t.Errorf("不正 Thinking Level のエラーがありません: %s", errBody)
	}

	// reasoning_effort 未指定でも保存できる（親を引き継ぐ）。
	resp, respBody = b.postPresets([]subagentPresetJSON{
		{Name: "省略サブ", Provider: "openrouter", Model: "beta/model", Description: "省略しても保存できる。"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("effort 省略保存のステータス = %d, want 200: %s", resp.StatusCode, respBody)
	}
	if presets := reloadConfig(t, cfg).Subagent.Presets; len(presets) != 1 || presets[0].ReasoningEffort != "" {
		t.Errorf("effort 省略保存の結果 = %+v", presets)
	}

	// 有効なモデルが 0 件でも既存の行は initial-data に載せ、選択肢だけを空にする（R-SUB-22a）。
	disableSubagentPresetModels(t, cfg)
	status, page = b.get("/options/subagent")
	if status != http.StatusOK {
		t.Fatalf("モデル 0 件の GET のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		`"groups":[]`, `"name":"省略サブ"`, `"invalid_selection":true`, `"provider":"openrouter"`, `"model":"beta/model"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("モデル 0 件の画面に %q がありません", want)
		}
	}
	if strings.Contains(page, "<optgroup") {
		t.Error("モデル 0 件の画面に選択肢が残っています")
	}
	assertSubagentShell(t, page)

	// 一覧を空にすると設定から削除される。
	resp, _ = b.postPresets(nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("空の保存のステータス = %d, want 200", resp.StatusCode)
	}
	if presets := reloadConfig(t, cfg).Subagent.Presets; len(presets) != 0 {
		t.Errorf("プリセットが残っています: %+v", presets)
	}
}
