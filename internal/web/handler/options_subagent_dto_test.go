package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsSubagentDTO は optionsSubagentView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsSubagentDTO(t *testing.T) {
	t.Parallel()
	view := optionsSubagentView{
		MaxDurationMin: 30,
		Presets: []optionsSubagentPresetView{{
			Name:                 "上位サブ",
			Description:          "高性能。難しい実装判断用。",
			Provider:             "openrouter",
			Model:                "alpha/model",
			ReasoningEffort:      "low",
			ReasoningLevels:      []string{"low"},
			InvalidSelection:     false,
			StaleReasoningEffort: true,
		}, {
			Name:             "旧サブ",
			Provider:         "gone",
			Model:            "old/model",
			InvalidSelection: true,
		}},
		Groups: []optionsSubagentModelGroupView{{
			Provider: "openrouter",
			Options: []optionsSubagentModelOptionView{
				{Index: 0, Provider: "openrouter", Model: "alpha/model", ReasoningLevels: []string{"low"}},
				{Index: 1, Provider: "openrouter", Model: "beta/model"},
			},
		}},
		Notice: noticeSubagentPresets,
		Error:  "テストエラー",
	}
	dto := newOptionsSubagentDTO(view, "/base", "token-1")
	if dto.MaxDurationMin != 30 {
		t.Errorf("dto.MaxDurationMin = %d, want 30", dto.MaxDurationMin)
	}
	if dto.BasePath != "/base" || dto.CSRFToken != "token-1" || dto.Notice != noticeSubagentPresets || dto.Error != "テストエラー" {
		t.Errorf("DTO = %+v, want base_path/csrf_token/notice/error を保持", dto)
	}
	if len(dto.Presets) != 2 || len(dto.Groups) != 1 || len(dto.Groups[0].Options) != 2 {
		t.Fatalf("DTO = %+v", dto)
	}
	first := dto.Presets[0]
	if first.Name != "上位サブ" || first.Description != "高性能。難しい実装判断用。" ||
		first.Provider != "openrouter" || first.Model != "alpha/model" ||
		first.ReasoningEffort != "low" || !first.StaleReasoningEffort || first.InvalidSelection {
		t.Errorf("Presets[0] = %+v", first)
	}
	if len(first.ReasoningLevels) != 1 || first.ReasoningLevels[0] != "low" {
		t.Errorf("Presets[0].ReasoningLevels = %v", first.ReasoningLevels)
	}
	if !dto.Presets[1].InvalidSelection {
		t.Errorf("Presets[1].InvalidSelection = false, want true")
	}
	if dto.Presets[1].ReasoningLevels == nil {
		t.Error("Presets[1].ReasoningLevels = nil, want 空配列")
	}
	opt := dto.Groups[0].Options[0]
	if opt.Index != 0 || opt.Provider != "openrouter" || opt.Model != "alpha/model" ||
		len(opt.ReasoningLevels) != 1 || opt.ReasoningLevels[0] != "low" {
		t.Errorf("Groups[0].Options[0] = %+v", opt)
	}
	if dto.Groups[0].Options[1].ReasoningLevels == nil {
		t.Error("Groups[0].Options[1].ReasoningLevels = nil, want 空配列")
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"max_duration_m":30`,
		`"presets":`,
		`"name":"上位サブ"`,
		`"description":"高性能。難しい実装判断用。"`,
		`"provider":"openrouter"`,
		`"model":"alpha/model"`,
		`"reasoning_effort":"low"`,
		`"reasoning_levels":["low"]`,
		`"reasoning_levels":[]`,
		`"invalid_selection":true`,
		`"stale_reasoning_effort":true`,
		`"groups":[{"provider":"openrouter","options":[{"index":0,"provider":"openrouter","model":"alpha/model","reasoning_levels":["low"]}`,
		`"notice":`,
		`"error":"テストエラー"`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
}

// TestOptionsSubagentShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsSubagentShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsSubagentDTO(optionsSubagentView{
		Presets: []optionsSubagentPresetView{{
			Name:            "上位</script>",
			Provider:        "openrouter",
			Model:           "alpha/model",
			ReasoningLevels: []string{"low"},
		}},
		Groups: []optionsSubagentModelGroupView{{
			Provider: "openrouter",
			Options: []optionsSubagentModelOptionView{
				{Index: 0, Provider: "openrouter", Model: "alpha/model", ReasoningLevels: []string{"low"}},
			},
		}},
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsSubagent, optionsSubagentPage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		"Freeman - サブエージェントの設定",
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-subagent-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-subagent.js",
		`\u003c/script\u003e`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 画面本体（フォーム）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(html, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, `assets/options.js`) {
		t.Error("shell が options.js を読んでいます（Svelte へ移したはず）")
	}
}
