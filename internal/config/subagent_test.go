package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// defaultSubagentForTest は既定値に変更を加えた subagent 節を返す。
func defaultSubagentForTest(mutate func(*SubagentConfig)) SubagentConfig {
	subagent := Defaults("").Subagent
	if mutate != nil {
		mutate(&subagent)
	}
	return subagent
}

// subagentBody は subagent 節だけを持つ config.json の本文を返す。
func subagentBody(t *testing.T, subagent SubagentConfig) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"subagent": subagent})
	if err != nil {
		t.Fatalf("設定本文の変換に失敗しました: %v", err)
	}
	return string(body)
}

// loadSubagentBody は home の config.json に本文を書いて読み込む。
func loadSubagentBody(t *testing.T, body string) (*Config, error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, body, 0o600)
	var buf bytes.Buffer
	return Load(slog.New(slog.NewTextHandler(&buf, nil)))
}

// subagentPresets は名前だけを変えたプリセット n 件を返す。
func subagentPresets(n int) []SubagentPreset {
	presets := make([]SubagentPreset, 0, n)
	for i := range n {
		presets = append(presets, SubagentPreset{
			Name:        fmt.Sprintf("preset-%d", i),
			Provider:    "opencode-go",
			Model:       "kimi-k3",
			Description: "調査用",
		})
	}
	return presets
}

// TestSubagentDefaults は subagent 節の既定値を固定する（§4.7）。
func TestSubagentDefaults(t *testing.T) {
	cfg, err := loadSubagentBody(t, `{}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	subagent := cfg.Subagent
	if !subagent.IsEnabled() {
		t.Error("既定で有効になっていません")
	}
	for _, item := range []struct {
		name string
		got  int
		want int
	}{
		{"max_duration_m", subagent.MaxDurationMin, 30},
		{"max_calls_per_call", subagent.MaxCallsPerCall, 200},
		{"max_tasks", subagent.MaxTasks, 8},
		{"max_parallel", subagent.MaxParallel, 4},
		{"max_concurrent", subagent.MaxConcurrent, 4},
		{"task_max_chars", subagent.TaskMaxChars, 20000},
	} {
		if item.got != item.want {
			t.Errorf("subagent.%s = %d, want %d", item.name, item.got, item.want)
		}
	}
	if subagent.MaxCostUSD != 0 || subagent.CallMaxCostUSD != 5.0 {
		t.Errorf("コスト上限の既定 = %v / %v, want 0 / 5.0", subagent.MaxCostUSD, subagent.CallMaxCostUSD)
	}
	if len(subagent.Presets) != 0 {
		t.Errorf("presets の既定 = %v, want 空", subagent.Presets)
	}
}

// TestSubagentPartialSectionDefaults は節の部分指定が既定値で補われ、
// 明示した 0 が潰れないことを確認する（§4.7）。
func TestSubagentPartialSectionDefaults(t *testing.T) {
	cfg, err := loadSubagentBody(t, `{"subagent": {"enabled": false}}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Subagent.IsEnabled() {
		t.Error("enabled: false が反映されていません")
	}
	if cfg.Subagent.MaxTasks != 8 || cfg.Subagent.MaxParallel != 4 || cfg.Subagent.TaskMaxChars != 20000 {
		t.Errorf("部分指定が既定値で補われていません: %+v", cfg.Subagent)
	}

	// 明示した 0 は既定値で潰さない（max_duration_m 0 は無制限、各コスト上限 0 は無効）。
	cfg, err = loadSubagentBody(t, `{"subagent": {
	  "max_duration_m": 0, "max_cost_usd": 0, "call_max_cost_usd": 0
	}}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Subagent.MaxDurationMin != 0 {
		t.Errorf("明示した 0 が既定値で潰れています: %+v", cfg.Subagent)
	}
	if cfg.Subagent.MaxCostUSD != 0 || cfg.Subagent.CallMaxCostUSD != 0 {
		t.Errorf("明示したコスト上限 0 が既定値で潰れています: %+v", cfg.Subagent)
	}
	if !cfg.Subagent.IsEnabled() {
		t.Error("enabled 未指定が false になっています")
	}
}

// TestSubagentZeroConcurrencyRejected は同時実行系の 0 が設定検証エラーになることを
// 確認する（A66 / R-SUB-22）。
func TestSubagentZeroConcurrencyRejected(t *testing.T) {
	for _, item := range []struct {
		name   string
		mutate func(*SubagentConfig)
		key    string
	}{
		{"max_parallel", func(s *SubagentConfig) { s.MaxParallel = 0 }, "subagent.max_parallel"},
		{"max_concurrent", func(s *SubagentConfig) { s.MaxConcurrent = 0 }, "subagent.max_concurrent"},
		{"max_tasks", func(s *SubagentConfig) { s.MaxTasks = 0 }, "subagent.max_tasks"},
		{"task_max_chars", func(s *SubagentConfig) { s.TaskMaxChars = 0 }, "subagent.task_max_chars"},
		{"max_calls_per_call", func(s *SubagentConfig) { s.MaxCallsPerCall = 0 }, "subagent.max_calls_per_call"},
	} {
		t.Run(item.name, func(t *testing.T) {
			body := subagentBody(t, defaultSubagentForTest(item.mutate))
			_, err := loadSubagentBody(t, body)
			if err == nil {
				t.Fatalf("%s = 0 がエラーになりませんでした", item.name)
			}
			if !strings.Contains(err.Error(), item.key) {
				t.Errorf("エラーに %s が含まれていません: %v", item.key, err)
			}
		})
	}

	// 0 が許される上限は受け付ける。
	body := subagentBody(t, defaultSubagentForTest(func(s *SubagentConfig) {
		s.MaxDurationMin = 0
		s.MaxCostUSD = 0
		s.CallMaxCostUSD = 0
	}))
	if _, err := loadSubagentBody(t, body); err != nil {
		t.Errorf("0 が許される上限でエラーになりました: %v", err)
	}
}

// TestSubagentMaxParallelExceedsMaxTasks は max_parallel <= max_tasks の検証を確認する。
func TestSubagentMaxParallelExceedsMaxTasks(t *testing.T) {
	body := subagentBody(t, defaultSubagentForTest(func(s *SubagentConfig) { s.MaxTasks = 2 }))
	_, err := loadSubagentBody(t, body)
	if err == nil {
		t.Fatal("max_parallel > max_tasks がエラーになりませんでした")
	}
	for _, want := range []string{"max_parallel", "max_tasks"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("エラーに %q が含まれていません: %v", want, err)
		}
	}
}

// TestSubagentPresetValidation はプリセットの検証規則を固定する（R-SUB-2a / A70e）。
func TestSubagentPresetValidation(t *testing.T) {
	valid := subagentPresets(1)
	tests := []struct {
		name    string
		presets []SubagentPreset
		wantErr string
	}{
		{name: "16 件は受け付ける", presets: subagentPresets(MaxSubagentPresets)},
		{name: "17 件はエラー", presets: subagentPresets(MaxSubagentPresets + 1), wantErr: "16 件以下"},
		{name: "名前が空", presets: []SubagentPreset{{Provider: "opencode-go", Model: "m", Description: "用途"}},
			wantErr: "名前が空"},
		{name: "名前が空白のみ", presets: []SubagentPreset{{Name: "  ", Provider: "opencode-go", Model: "m", Description: "用途"}},
			wantErr: "名前が空"},
		{name: "名前が 41 ルーン", presets: []SubagentPreset{{Name: strings.Repeat("あ", 41), Provider: "opencode-go", Model: "m", Description: "用途"}},
			wantErr: "40 文字以内"},
		{name: "名前に制御文字", presets: []SubagentPreset{{Name: "上\t位", Provider: "opencode-go", Model: "m", Description: "用途"}},
			wantErr: "制御文字"},
		{name: "名前が重複", presets: []SubagentPreset{valid[0], valid[0]}, wantErr: "重複"},
		{name: "provider が空", presets: []SubagentPreset{{Name: "上位", Model: "m", Description: "用途"}},
			wantErr: "provider が空"},
		{name: "model が空", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Description: "用途"}},
			wantErr: "model が空"},
		{name: "説明が空", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m"}},
			wantErr: "description が空"},
		{name: "説明が空白のみ", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m", Description: "   "}},
			wantErr: "description が空"},
		{name: "説明が 201 ルーン", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: strings.Repeat("あ", 201)}}, wantErr: "200 文字以内"},
		{name: "説明に改行", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "調査用\n2 行目"}}, wantErr: "制御文字"},
		{name: "Thinking Level が正常", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "用途", ReasoningEffort: "high"}}},
		{name: "Thinking Level が大文字", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "用途", ReasoningEffort: "HIGH"}}},
		{name: "Thinking Level が空白付き", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "用途", ReasoningEffort: " high "}}},
		{name: "Thinking Level が不正値", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "用途", ReasoningEffort: "bogus"}}, wantErr: "reasoning_effort が不正"},
		{name: "Thinking Level が空欄のみ", presets: []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m",
			Description: "用途", ReasoningEffort: "   "}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSubagentPresets(test.presets)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("エラーになりました: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("エラーになりませんでした（want %q）", test.wantErr)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("エラー = %v, want %q を含む", err, test.wantErr)
			}
		})
	}

	// 設定読み込み経由でも同じ規則で落ちる（A70e）。
	body := subagentBody(t, defaultSubagentForTest(func(s *SubagentConfig) {
		s.Presets = []SubagentPreset{{Name: "上位", Provider: "opencode-go", Model: "m", Description: " "}}
	}))
	if _, err := loadSubagentBody(t, body); err == nil {
		t.Error("説明が空白のみのプリセットが設定読み込みでエラーになりませんでした")
	}
}

// TestSubagentPresetProviderNotValidated は provider の存在とモデルの有効性を
// 設定読み込みでは検証しないことを確認する（§4.7）。
func TestSubagentPresetProviderNotValidated(t *testing.T) {
	body := subagentBody(t, defaultSubagentForTest(func(s *SubagentConfig) {
		s.Presets = []SubagentPreset{{Name: "上位", Provider: "unknown", Model: "unknown-model", Description: "用途"}}
	}))
	if _, err := loadSubagentBody(t, body); err != nil {
		t.Errorf("未知の provider で設定読み込みが失敗しました: %v", err)
	}
}

// TestSubagentSnapshotRoundTrip は保存 → 再読込 → ForSession の往復と、
// 子向けの Enabled=false が親の設定へ漏れないことを確認する（§5 M1-1）。
func TestSubagentSnapshotRoundTrip(t *testing.T) {
	body := subagentBody(t, defaultSubagentForTest(func(s *SubagentConfig) {
		s.Presets = subagentPresets(2)
	}))
	cfg, err := loadSubagentBody(t, body)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}

	snapshot := cfg.Snapshot()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	loaded, err := ParseSnapshot(string(data))
	if err != nil {
		t.Fatalf("ParseSnapshot が失敗しました: %v", err)
	}
	if loaded.Subagent == nil {
		t.Fatal("保存したスナップショットに subagent 節がありません")
	}
	if len(loaded.Subagent.Presets) != 2 || loaded.Subagent.Presets[1].Name != "preset-1" {
		t.Errorf("presets の往復 = %+v", loaded.Subagent.Presets)
	}
	if !loaded.Subagent.IsEnabled() {
		t.Error("enabled の往復が false になっています")
	}

	effective := cfg.ForSession(loaded)
	if !effective.Subagent.IsEnabled() || len(effective.Subagent.Presets) != 2 {
		t.Errorf("ForSession の subagent 節 = %+v", effective.Subagent)
	}

	// 子向けに Enabled=false を書き換えても、親の設定とスナップショットは変わらない。
	disabled := false
	loaded.Subagent.Enabled = &disabled
	loaded.Subagent.Presets[0].Name = "changed"
	if !cfg.Subagent.IsEnabled() {
		t.Error("スナップショットの書き換えが現在の設定へ漏れています")
	}
	if cfg.Subagent.Presets[0].Name != "preset-0" {
		t.Error("スナップショットの presets が現在の設定と共有されています")
	}
	if child := cfg.ForSession(loaded); child.Subagent.IsEnabled() {
		t.Error("子向けの Enabled=false が ForSession に反映されていません")
	}
	if !effective.Subagent.IsEnabled() {
		t.Error("先に作った ForSession の結果が共有されています")
	}

	// subagent 節の無い既存セッションは現在の設定を使う。
	disabledCfg := *cfg
	disabledValue := false
	disabledCfg.Subagent.Enabled = &disabledValue
	if got := disabledCfg.ForSession(&Snapshot{}); got.Subagent.IsEnabled() {
		t.Error("subagent 節が無いスナップショットで現在の設定が使われていません")
	}
}
