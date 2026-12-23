package tool_test

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"freeman/internal/tool"
)

// TestEnvironmentInfoReturnsAllowlistedValues は許可リストの項目だけを
// key: value 形式で返すことと、空項目を載せないことを確認する。
func TestEnvironmentInfoReturnsAllowlistedValues(t *testing.T) {
	item := tool.NewEnvironmentInfo(tool.EnvironmentInfoValues{
		Home:           `C:\Users\example\.freeman`,
		SkillsDir:      `C:\Users\example\.freeman\skills`,
		ConfigPath:     `C:\Users\example\.freeman\config.json`,
		SessionsDir:    `C:\Users\example\.freeman\sessions`,
		DBPath:         `C:\Users\example\.freeman\freeman.sqlite`,
		MCPCacheFile:   `C:\Users\example\.freeman\mcp\tools.json`,
		CWD:            `C:\work`,
		SessionDir:     `C:\Users\example\.freeman\sessions\s1`,
		TranscriptPath: `C:\Users\example\.freeman\sessions\s1\transcript.json`,
		Platform:       "windows/amd64",
	})
	if item.Definition().Name != tool.EnvironmentInfoName || tool.EnvironmentInfoName != "environment_info" {
		t.Fatalf("名前 = %q", item.Definition().Name)
	}
	if !strings.Contains(item.Definition().Description, "FREEMAN_HOME") ||
		!strings.Contains(item.Definition().Description, "スキル") {
		t.Errorf("説明文に検索キーワードがありません: %s", item.Definition().Description)
	}
	outcome, err := item.Execute(context.Background(), json.RawMessage("{}"), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if outcome.Failed {
		t.Fatalf("実行に失敗しました: %s", outcome.Text)
	}
	for _, want := range []string{
		`FREEMAN_HOME: C:\Users\example\.freeman`,
		`skills_dir: C:\Users\example\.freeman\skills`,
		`config_path: C:\Users\example\.freeman\config.json`,
		`sessions_dir: C:\Users\example\.freeman\sessions`,
		`db_path: C:\Users\example\.freeman\freeman.sqlite`,
		`mcp_cache_file: C:\Users\example\.freeman\mcp\tools.json`,
		`cwd: C:\work`,
		`session_dir: C:\Users\example\.freeman\sessions\s1`,
		`transcript_path: C:\Users\example\.freeman\sessions\s1\transcript.json`,
		"platform: windows/amd64",
	} {
		if !strings.Contains(outcome.Text, want) {
			t.Errorf("結果に %q がありません:\n%s", want, outcome.Text)
		}
	}

	// 空項目は載せず、Platform が空なら実行環境で埋める。
	empty := tool.NewEnvironmentInfo(tool.EnvironmentInfoValues{Home: `C:\home`})
	outcome, err = empty.Execute(context.Background(), json.RawMessage("{}"), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if strings.Contains(outcome.Text, "skills_dir:") || strings.Contains(outcome.Text, "config_path:") {
		t.Errorf("空項目が載っています:\n%s", outcome.Text)
	}
	wantPlatform := runtime.GOOS + "/" + runtime.GOARCH
	if !strings.Contains(outcome.Text, "platform: "+wantPlatform) {
		t.Errorf("platform が実行環境で埋まっていません:\n%s", outcome.Text)
	}
}

// TestEnvironmentInfoRejectsUnknownArguments は未知キーと非オブジェクトを
// 失敗結果にすることを確認する（R-TOL-11 と同じ規則）。
func TestEnvironmentInfoRejectsUnknownArguments(t *testing.T) {
	item := tool.NewEnvironmentInfo(tool.EnvironmentInfoValues{Home: `C:\home`})
	for _, args := range []string{`{"bogus":1}`, `[]`, ``} {
		outcome, err := item.Execute(context.Background(), json.RawMessage(args), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute(%s) が失敗しました: %v", args, err)
		}
		if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
			t.Errorf("引数 %s は失敗結果にする想定です: %+v", args, outcome)
		}
	}
}
