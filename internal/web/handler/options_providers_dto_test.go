package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/provider"
	"freeman/internal/web/chat"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsProvidersDTO は optionsProvidersView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsProvidersDTO(t *testing.T) {
	t.Parallel()
	view := optionsProvidersView{
		Profiles: []chat.ProfileModels{{
			Name:             "openrouter",
			DefaultModel:     "alpha/model",
			APIKeyConfigured: true,
			APIKeyEnv:        "OPENROUTER_API_KEY",
			Default:          true,
			Configured:       true,
			Models: []provider.Model{
				{ID: "alpha/model", Name: "Alpha", ContextLength: 42100},
				{ID: "beta/model", Disabled: true},
				{ID: "gamma/model", ContextLength: 421},
			},
		}, {
			Name: "opencode-go",
		}},
		ProviderNotices: map[string]*optionsProviderNotice{
			"openrouter": {Kind: "error", Message: "モデルを1つ以上選択してください。"},
		},
	}
	dto := newOptionsProvidersDTO(view, "/base", "token-1")
	if dto.BasePath != "/base" || dto.CSRFToken != "token-1" {
		t.Errorf("DTO = %+v, want base_path/csrf_token を保持", dto)
	}
	if len(dto.Profiles) != 2 {
		t.Fatalf("Profiles = %d 件, want 2", len(dto.Profiles))
	}
	first := dto.Profiles[0]
	if first.Name != "openrouter" || !first.DefaultProfile || !first.APIKeyConfigured ||
		first.APIKeyEnv != "OPENROUTER_API_KEY" || first.DefaultModel != "alpha/model" || !first.HasModels {
		t.Errorf("Profiles[0] = %+v", first)
	}
	if first.Notice == nil || first.Notice.Kind != "error" || first.Notice.Message != "モデルを1つ以上選択してください。" {
		t.Errorf("Profiles[0].Notice = %+v", first.Notice)
	}
	if dto.Profiles[1].Notice != nil {
		t.Errorf("Profiles[1].Notice = %+v, want nil", dto.Profiles[1].Notice)
	}
	if dto.Profiles[1].HasModels {
		t.Error("Profiles[1].HasModels = true, want false（モデル無し）")
	}
	if len(first.Models) != 3 {
		t.Fatalf("Models = %d 件, want 3", len(first.Models))
	}
	wantLabels := []string{"42.1k", "", "421"}
	for i, want := range wantLabels {
		if first.Models[i].ContextTokensLabel != want {
			t.Errorf("Models[%d].ContextTokensLabel = %q, want %q", i, first.Models[i].ContextTokensLabel, want)
		}
	}
	if first.Models[1].Disabled != true {
		t.Error("Models[1].Disabled = false, want true")
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"profiles":`,
		`"name":"openrouter"`,
		`"default_profile":true`,
		`"api_key_configured":true`,
		`"api_key_env":"OPENROUTER_API_KEY"`,
		`"has_models":true`,
		`"notice":{"kind":"error","message":"モデルを1つ以上選択してください。"}`,
		`"notice":null`,
		`"context_tokens_label":"42.1k"`,
		`"context_tokens_label":""`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
	// API キー自体は DTO に載せない（設定済みフラグと環境変数名だけ）。
	if strings.Contains(string(raw), `"api_key":`) {
		t.Errorf("DTO JSON に API キー本体のフィールドがあります: %s", raw)
	}
}

// TestOptionsProvidersShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsProvidersShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsProvidersDTO(optionsProvidersView{
		Profiles: []chat.ProfileModels{{
			Name:   "openrouter",
			Models: []provider.Model{{ID: "alpha</script>"}},
		}},
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsProviders, optionsProvidersPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		"Freeman - プロバイダの設定",
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-providers-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-providers.js",
		`\u003c/script\u003e`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム）は Svelte 側が描くため、shell に残っていないこと。
	// ただし subagent 画面向けの options.js もこの画面では読まない。
	if strings.Contains(html, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, `assets/options.js`) {
		t.Error("shell が options.js を読んでいます（Svelte へ移したはず）")
	}
	if strings.Contains(html, `id="confirm-root"`) || strings.Contains(html, "confirm.js") {
		t.Error("shell に confirm-dialog が残っています（Svelte Dialog へ移したはず）")
	}
}
