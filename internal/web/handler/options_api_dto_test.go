package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsAPIDTO は optionsAPIView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsAPIDTO(t *testing.T) {
	t.Parallel()
	dto := newOptionsAPIDTO(optionsAPIView{
		Configured:  true,
		FromEnv:     false,
		IssuedToken: "issued-token-1",
		Notice:      noticeAPITokenCleared,
	}, "/base", "token-1")
	if !dto.Configured {
		t.Errorf("Configured = false, want true")
	}
	if dto.FromEnv {
		t.Errorf("FromEnv = true, want false")
	}
	if dto.IssuedToken != "issued-token-1" {
		t.Errorf("IssuedToken = %q", dto.IssuedToken)
	}
	if dto.Notice != noticeAPITokenCleared {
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
		`"configured":true`,
		`"from_env":false`,
		`"issued_token":"issued-token-1"`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
}

// TestOptionsAPIShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsAPIShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsAPIDTO(optionsAPIView{
		Configured:  true,
		IssuedToken: "token</script>",
		Notice:      noticeAPITokenCleared,
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsAPI, optionsAPIPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-api-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-api.js",
		`\u003c/script\u003e`,
		"Freeman - API トークンの設定",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム・発行トークンの表示）は Svelte 側が描くため、shell に残っていないこと。
	// トークン自体は初期データ JSON の issued_token に一度だけ入る（再取得口は無い）。
	if strings.Contains(html, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if !strings.Contains(html, `"issued_token":"token\u003c/script\u003e"`) {
		t.Errorf("issued_token が初期データ JSON にエスケープされて入りません: %s", html)
	}
}
