package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/i18n"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsConfigDTO は optionsConfigView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsConfigDTO(t *testing.T) {
	t.Parallel()
	dto := newOptionsConfigDTO(optionsConfigView{
		Changed: true,
		Blocked: msgConfigReloadBusy,
		Notice:  noticeConfigReloaded,
		Error:   msgConfigReloadFailed,
	}, "/base", "token-1", i18n.LocaleJA)
	if !dto.Changed {
		t.Errorf("Changed = false, want true")
	}
	if dto.Blocked != msgConfigReloadBusy {
		t.Errorf("Blocked = %q", dto.Blocked)
	}
	if dto.Notice != noticeConfigReloaded {
		t.Errorf("Notice = %q", dto.Notice)
	}
	if dto.Error != msgConfigReloadFailed {
		t.Errorf("Error = %q", dto.Error)
	}
	if dto.BasePath != "/base" {
		t.Errorf("BasePath = %q", dto.BasePath)
	}
	if dto.CSRFToken != "token-1" {
		t.Errorf("CSRFToken = %q", dto.CSRFToken)
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"changed":true`,
		`"locale":"ja"`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
}

// TestOptionsConfigShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsConfigShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsConfigDTO(optionsConfigView{
		Blocked: "blocked</script>",
		Notice:  noticeConfigReloaded,
	}, "", "token-1", i18n.LocaleJA)
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsConfig, optionsConfigPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-config-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-config.js",
		`\u003c/script\u003e`,
		"Freeman - " + i18n.T(i18n.LocaleJA, "options.page.config", nil),
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム・状態文言）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(html, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, "config.json に変更はありません") {
		t.Error("shell に状態文言が残っています（Svelte へ移したはず）")
	}
}
