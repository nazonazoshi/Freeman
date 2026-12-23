package tool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/shell"
	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// newRegistry はテスト用に bash / edit / write を登録した Registry を作る。
func newRegistry(t *testing.T) *tool.Registry {
	t.Helper()
	registry, err := tool.NewRegistry(tool.NewBash(0, shell.Spec{}), tool.NewEdit(), tool.NewWrite())
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	return registry
}

// TestRegistryDefinitionsAreStable はツール定義の並びと JSON Schema を確認する。
func TestRegistryDefinitionsAreStable(t *testing.T) {
	registry := newRegistry(t)
	names := registry.Names()
	want := []string{"bash", "edit", "write"}
	if len(names) != len(want) {
		t.Fatalf("ツール名 = %v, want %v", names, want)
	}
	for index, name := range want {
		if names[index] != name {
			t.Fatalf("ツール名 = %v, want %v", names, want)
		}
	}
	for _, definition := range registry.Definitions() {
		if definition.Description == "" {
			t.Errorf("%s の説明が空です", definition.Name)
		}
		if !strings.Contains(string(definition.Parameters), `"additionalProperties": false`) {
			t.Errorf("%s のスキーマが厳密ではありません: %s", definition.Name, definition.Parameters)
		}
	}
}

// TestRegistryRejectsDuplicateToolNames は名前の重複を拒否することを確認する。
func TestRegistryRejectsDuplicateToolNames(t *testing.T) {
	if _, err := tool.NewRegistry(tool.NewEdit(), tool.NewEdit()); err == nil {
		t.Fatal("重複したツール名が拒否されていません")
	}
}

// TestMarkInvokeOnlyRejectsUnregistered は未登録名をエラーにすることを確認する。
func TestMarkInvokeOnlyRejectsUnregistered(t *testing.T) {
	registry := newRegistry(t)
	if err := registry.MarkInvokeOnly("nope"); err == nil {
		t.Fatal("未登録名がエラーになっていません")
	}
	if err := registry.MarkInvokeOnly("bash"); err != nil {
		t.Fatalf("登録済み名の MarkInvokeOnly が失敗しました: %v", err)
	}
	if !registry.IsInvokeOnly("bash") || registry.IsInvokeOnly("edit") {
		t.Fatalf("IsInvokeOnly = bash:%v edit:%v, want true/false",
			registry.IsInvokeOnly("bash"), registry.IsInvokeOnly("edit"))
	}
}

// TestRegistryRejectsUnknownToolAndInvalidJSON は未知ツールと引数不正を失敗結果にする。
func TestRegistryRejectsUnknownToolAndInvalidJSON(t *testing.T) {
	registry := newRegistry(t)
	execCtx := bashExec(t)

	unknown, err := registry.Execute(t.Context(), "fetchurl", `{}`, execCtx)
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if !unknown.Failed || !strings.Contains(unknown.Text, "unknown tool") {
		t.Errorf("結果 = %+v", unknown)
	}

	invalid, err := registry.Execute(t.Context(), "bash", `{"command":`, execCtx)
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if !invalid.Failed || !strings.Contains(invalid.Text, "JSON") {
		t.Errorf("結果 = %+v", invalid)
	}
}

// TestRegistrySavesUniqueFullOutputPerCall は A32 の契約を確認する。
func TestRegistrySavesUniqueFullOutputPerCall(t *testing.T) {
	registry := newRegistry(t)
	execCtx := bashExec(t)
	execCtx.OutputMaxChars = 200
	command := `{"command":` + quoteJSONForToolTest(testutil.ToolHelperCommand("seq", "500")) + `,"description":"大量出力"}`

	first, err := registry.Execute(t.Context(), "bash", command, execCtx)
	if err != nil {
		t.Fatalf("1 回目の実行に失敗しました: %v", err)
	}
	second, err := registry.Execute(t.Context(), "bash", command, execCtx)
	if err != nil {
		t.Fatalf("2 回目の実行に失敗しました: %v", err)
	}

	if !first.Truncated || !second.Truncated {
		t.Fatalf("切り詰められていません: %+v / %+v", first, second)
	}
	if first.FullOutputPath == second.FullOutputPath {
		t.Fatalf("全文パスが同一です: %s", first.FullOutputPath)
	}
	if len([]rune(first.Text)) > 200 || len([]rune(second.Text)) > 200 {
		t.Errorf("返却が上限を超えています: %d / %d", len([]rune(first.Text)), len([]rune(second.Text)))
	}
	for _, path := range []string{first.FullOutputPath, second.FullOutputPath} {
		if filepath.Dir(path) != filepath.Join(execCtx.SessionDir, "outputs") {
			t.Errorf("保存先 = %s, want sessions/<id>/outputs", path)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("全文を読めませんでした: %v", readErr)
		}
		if !strings.Contains(string(data), "500") || !strings.Contains(string(data), "exit code: 0") {
			t.Errorf("全文が保存されていません: %s", path)
		}
	}
	if !strings.Contains(first.Text, first.FullOutputPath) {
		t.Errorf("結果に全文パスがありません: %s", first.Text)
	}

	// 連番を明示的に揃えても上書きしない。
	execCtx.Seq = 0
	duplicate, err := registry.Execute(t.Context(), "bash", command,
		tool.ExecContext{
			CWD: execCtx.CWD, SessionDir: execCtx.SessionDir, Turn: 1, Seq: 1, OutputMaxChars: 200,
		})
	if err != nil {
		t.Fatalf("3 回目の実行に失敗しました: %v", err)
	}
	if duplicate.FullOutputPath == first.FullOutputPath || duplicate.FullOutputPath == second.FullOutputPath {
		t.Fatalf("既存の全文を上書きしています: %s", duplicate.FullOutputPath)
	}
}

// TestRegistryTruncatesFailureOutput は A5 の契約を Registry 経由で確認する。
func TestRegistryTruncatesFailureOutput(t *testing.T) {
	registry := newRegistry(t)
	execCtx := bashExec(t)
	execCtx.OutputMaxChars = 2000

	// 中間にエラー、末尾に大量のノイズを出す失敗コマンド。
	arguments := `{"command":` + quoteJSONForToolTest(testutil.ToolHelperCommand("noise-fail")) +
		`,"description":"失敗の確認"}`

	result, err := registry.Execute(t.Context(), "bash", arguments, execCtx)
	if err != nil {
		t.Fatalf("実行に失敗しました: %v", err)
	}
	if !result.Failed || result.ExitCode != 1 {
		t.Fatalf("結果 = %+v, want 失敗", result)
	}
	if !result.Truncated || result.FullOutputPath == "" {
		t.Fatalf("切り詰められていません: %+v", result)
	}
	for _, want := range []string{"--- FAIL: TestSomething", "…[truncated; full output: " + result.FullOutputPath} {
		if !strings.Contains(result.Text, want) {
			t.Errorf("本文に %q がありません: %s", want, result.Text)
		}
	}
	if len([]rune(result.Text)) > execCtx.OutputMaxChars {
		t.Errorf("返却文字数 = %d, want <= %d", len([]rune(result.Text)), execCtx.OutputMaxChars)
	}
}

// quoteJSONForToolTest は文字列を JSON 文字列にする。
func quoteJSONForToolTest(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
