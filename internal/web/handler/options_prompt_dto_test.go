package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsPromptDTO は optionsPromptView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsPromptDTO(t *testing.T) {
	t.Parallel()
	dto := newOptionsPromptDTO(optionsPromptView{
		SystemPromptAppend: "回答は日本語で行う。",
		Notice:             noticePromptSaved,
	}, "/base", "token-1")
	if dto.SystemPromptAppend != "回答は日本語で行う。" {
		t.Errorf("SystemPromptAppend = %q", dto.SystemPromptAppend)
	}
	if dto.Notice != noticePromptSaved {
		t.Errorf("Notice = %q", dto.Notice)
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
		`"system_prompt_append":"回答は日本語で行う。"`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
}

// TestOptionsPromptShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsPromptShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsPromptDTO(optionsPromptView{
		SystemPromptAppend: "追記</script>",
		Notice:             noticePromptSaved,
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsPrompt, optionsPromptPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-prompt-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-prompt.js",
		`\u003c/script\u003e`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(html, `name="system_prompt_append"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
}
