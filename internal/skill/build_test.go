package skill

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/tool"
)

// TestBuildSearchInvoke はスキルが tool_search → tool_invoke で辿れることを
// Build まで通して検証する。
func TestBuildSearchInvoke(t *testing.T) {
	home := t.TempDir()
	items, _ := deployAndLoad(t, home)
	if len(items) == 0 {
		t.Fatal("スキルが登録されていません")
	}

	built, err := tool.Build(tool.BuildInput{
		BashTimeout: time.Second,
		MCP:         items,
		InvokeOnly:  invokeOnlyNames(items),
	})
	if err != nil {
		t.Fatalf("Build が失敗しました: %v", err)
	}
	registry := built.Registry

	// tool_search でスキルが引けること。
	search, ok := registry.Lookup("tool_search")
	if !ok {
		t.Fatal("tool_search が登録されていません")
	}
	outcome, err := search.Execute(context.Background(),
		json.RawMessage(`{"query":"config reference"}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("tool_search が失敗しました: %v", err)
	}
	if !strings.Contains(outcome.Text, "skill_freeman-config-reference") {
		t.Errorf("検索結果にスキルが載っていません: %s", outcome.Text)
	}

	// 公開一覧（tools 配列）に載っていないこと。
	for _, def := range registry.Definitions() {
		if def.Name == "skill_freeman-config-reference" {
			t.Errorf("スキルが公開一覧に載っています: %s", def.Name)
		}
	}

	// tool_invoke で本文が読めること。
	invoke, ok := registry.Lookup("tool_invoke")
	if !ok {
		t.Fatal("tool_invoke が登録されていません")
	}
	outcome, err = invoke.Execute(context.Background(), json.RawMessage(
		`{"name":"skill_freeman-config-reference","arguments":{}}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("tool_invoke が失敗しました: %v", err)
	}
	if outcome.Failed {
		t.Fatalf("スキルの読み出しに失敗しました: %s", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "config.json") {
		t.Errorf("invoke の結果にスキル本文がありません: %.200s", outcome.Text)
	}
	if strings.Contains(outcome.Text, "name: freeman-config-reference") {
		t.Errorf("invoke の結果に frontmatter が含まれています: %.200s", outcome.Text)
	}

	// 直接実行は拒否されること（invoke-only）。Registry.Execute を通す経路で確認する。
	result, err := registry.Execute(context.Background(), "skill_freeman-config-reference", "{}",
		tool.ExecContext{CWD: t.TempDir(), SessionDir: filepath.Join(t.TempDir(), "s"), Turn: 1, Seq: 1})
	if err != nil {
		t.Fatalf("直接実行でエラーが発生しました: %v", err)
	}
	if !result.Failed {
		t.Errorf("invoke-only のスキルが直接実行できてしまいました: %s", result.Text)
	}
	if !strings.Contains(result.Text, "must be invoked via tool_invoke") {
		t.Errorf("invoke-only の拒否文言が期待と違います: %s", result.Text)
	}
}

// invokeOnlyNames はスキルツールの名前一覧を返す。
func invokeOnlyNames(items []tool.Tool) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Definition().Name)
	}
	return names
}
