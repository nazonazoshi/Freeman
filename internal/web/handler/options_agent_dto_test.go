package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsAgentDTO は optionsAgentView から DTO への変換を固定する。
func TestNewOptionsAgentDTO(t *testing.T) {
	t.Parallel()
	dto := newOptionsAgentDTO(optionsAgentView{
		MaxDurationMin: 45,
		Notice:         noticeAgentSaved,
	}, "/base", "token-1")
	if dto.MaxDurationMin != 45 || dto.Notice != noticeAgentSaved || dto.BasePath != "/base" || dto.CSRFToken != "token-1" {
		t.Errorf("DTO = %+v", dto)
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"max_duration_m":45`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
}

// TestOptionsAgentShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsAgentShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsAgentDTO(optionsAgentView{
		MaxDurationMin: 15,
		Notice:         noticeAgentSaved,
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsAgent, optionsAgentPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		"Freeman - エージェントの設定",
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-agent-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-agent.js",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
}
