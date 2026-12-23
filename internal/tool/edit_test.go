package tool_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// writeFile はテスト用ファイルを作る。
func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("ディレクトリを作成できませんでした: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("ファイルを作成できませんでした: %v", err)
	}
}

// readFile はテスト用ファイルを読む。
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ファイルを読めませんでした: %v", err)
	}
	return string(data)
}

// TestEditFailsWhenOldTextMissing は A2 の契約を確認する。
func TestEditFailsWhenOldTextMissing(t *testing.T) {
	execCtx := bashExec(t)
	path := filepath.Join(execCtx.CWD, "app.go")
	original := "package main\n\nfunc main() {}\n"
	writeFile(t, path, original, 0o644)

	result := runTool(t, tool.NewEdit(), execCtx,
		`{"path":"app.go","old_text":"func run()","new_text":"func run2()"}`)

	if !result.Failed {
		t.Fatalf("失敗になっていません: %+v", result)
	}
	if !strings.HasPrefix(result.Text, "ERROR: ") || !strings.Contains(result.Text, "old_text not found") {
		t.Errorf("本文 = %q, want ERROR: old_text not found", result.Text)
	}
	if !strings.Contains(result.Text, "Read the current content") {
		t.Errorf("再読の案内がありません: %s", result.Text)
	}
	if got := readFile(t, path); got != original {
		t.Errorf("ファイルが変更されています: %q", got)
	}
}

// TestEditReportsSwappedOldAndNewText は old_text と new_text の取り違えを名指しする。
func TestEditReportsSwappedOldAndNewText(t *testing.T) {
	execCtx := bashExec(t)
	path := filepath.Join(execCtx.CWD, "app.go")
	original := "package main\n\nfunc main() {}\n"
	writeFile(t, path, original, 0o644)

	// new_text（置換後）を old_text に、ファイル内の現物を new_text に置いた誤り。
	result := runTool(t, tool.NewEdit(), execCtx,
		`{"path":"app.go","old_text":"func run2()","new_text":"func main()"}`)

	if !result.Failed {
		t.Fatalf("失敗になっていません: %+v", result)
	}
	if !strings.Contains(result.Text, "old_text not found") ||
		!strings.Contains(result.Text, "look swapped") {
		t.Errorf("本文 = %q, want 取り違えの指摘", result.Text)
	}
	if got := readFile(t, path); got != original {
		t.Errorf("ファイルが変更されています: %q", got)
	}
}

// TestEditFailsWhenOldTextIsNotUnique は A3 の契約を確認する。
func TestEditFailsWhenOldTextIsNotUnique(t *testing.T) {
	execCtx := bashExec(t)
	path := filepath.Join(execCtx.CWD, "dup.txt")
	original := "alpha\nbeta\nvalue = 1\ngamma\nvalue = 1\ndelta\nvalue = 1\n"
	writeFile(t, path, original, 0o644)

	result := runTool(t, tool.NewEdit(), execCtx,
		`{"path":"dup.txt","old_text":"value = 1","new_text":"value = 2"}`)

	if !result.Failed {
		t.Fatalf("失敗になっていません: %+v", result)
	}
	for _, want := range []string{"ERROR: ", "not unique", "3 matches", "3, 5, 7"} {
		if !strings.Contains(result.Text, want) {
			t.Errorf("本文に %q がありません: %s", want, result.Text)
		}
	}
	if got := readFile(t, path); got != original {
		t.Errorf("ファイルが変更されています: %q", got)
	}
}

// TestEditReplaceAllAndPreservesMode は replace_all と権限引き継ぎを確認する。
func TestEditReplaceAllAndPreservesMode(t *testing.T) {
	execCtx := bashExec(t)
	path := filepath.Join(execCtx.CWD, "script.sh")
	writeFile(t, path, "echo a\necho a\n", 0o640)

	result := runTool(t, tool.NewEdit(), execCtx,
		`{"path":"script.sh","old_text":"echo a","new_text":"echo b","replace_all":true}`)

	if result.Failed {
		t.Fatalf("失敗しました: %+v", result)
	}
	if !strings.HasPrefix(result.Text, "OK: ") || !strings.Contains(result.Text, "2 replacements") {
		t.Errorf("本文 = %q", result.Text)
	}
	if got := readFile(t, path); got != "echo b\necho b\n" {
		t.Errorf("置換結果 = %q", got)
	}
	testutil.AssertFileMode(t, path, 0o640)
	if strings.Contains(result.Text, "echo b") {
		t.Error("成功結果にファイル全体が含まれています（R-TOL-5）")
	}
}

// TestEditAcceptsAbsolutePathOutsideCWD は A27 の契約を確認する。
func TestEditAcceptsAbsolutePathOutsideCWD(t *testing.T) {
	execCtx := bashExec(t)
	transcriptDir := t.TempDir()
	transcriptPath := filepath.Join(transcriptDir, "transcript.json")
	writeFile(t, transcriptPath, `[{"role":"user","content":"old"}]`+"\n", 0o600)

	result := runTool(t, tool.NewEdit(), execCtx,
		`{"path":`+quoteJSONForToolTest(transcriptPath)+`,"old_text":"old","new_text":"new"}`)

	if result.Failed {
		t.Fatalf("失敗しました: %+v", result)
	}
	if !strings.Contains(readFile(t, transcriptPath), "new") {
		t.Error("セッション外の transcript が編集されていません")
	}
}

// TestEditRejectsUnknownKeyAndTypeMismatch は引数の追加検証を確認する（R-TOL-11）。
func TestEditRejectsUnknownKeyAndTypeMismatch(t *testing.T) {
	execCtx := bashExec(t)
	writeFile(t, filepath.Join(execCtx.CWD, "a.txt"), "x\n", 0o644)

	tests := []struct {
		name      string
		arguments string
		wantSub   string
	}{
		{name: "未知キー", arguments: `{"path":"a.txt","old_text":"x","new_text":"y","extra":true}`,
			wantSub: "unknown field"},
		{name: "replace_all の型", arguments: `{"path":"a.txt","old_text":"x","new_text":"y","replace_all":"yes"}`,
			wantSub: "cannot unmarshal"},
		{name: "old_text 欠落", arguments: `{"path":"a.txt","new_text":"y"}`, wantSub: "old_text is required"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := runTool(t, tool.NewEdit(), execCtx, test.arguments)
			if !result.Failed || !strings.Contains(result.Text, test.wantSub) {
				t.Fatalf("結果 = %q, want %q を含む失敗", result.Text, test.wantSub)
			}
			if got := readFile(t, filepath.Join(execCtx.CWD, "a.txt")); got != "x\n" {
				t.Errorf("ファイルが変更されています: %q", got)
			}
		})
	}
}

// TestWriteCreatesParentsAndReportsOverwrite は R-TOL-7 / R-TOL-8 を確認する。
func TestWriteCreatesParentsAndReportsOverwrite(t *testing.T) {
	execCtx := bashExec(t)

	created := runTool(t, tool.NewWrite(), execCtx,
		`{"path":"nested/dir/new.txt","content":"line1\nline2\n"}`)
	if created.Failed {
		t.Fatalf("作成に失敗しました: %+v", created)
	}
	if !strings.Contains(created.Text, "created") || !strings.Contains(created.Text, "2 lines") {
		t.Errorf("本文 = %q", created.Text)
	}
	path := filepath.Join(execCtx.CWD, "nested/dir/new.txt")
	if got := readFile(t, path); got != "line1\nline2\n" {
		t.Errorf("内容 = %q", got)
	}

	overwritten := runTool(t, tool.NewWrite(), execCtx,
		`{"path":"nested/dir/new.txt","content":"only\n"}`)
	if overwritten.Failed {
		t.Fatalf("上書きに失敗しました: %+v", overwritten)
	}
	if !strings.Contains(overwritten.Text, "overwritten") || !strings.Contains(overwritten.Text, "was 2 lines") {
		t.Errorf("本文 = %q, want overwritten と元の行数", overwritten.Text)
	}
	if got := readFile(t, path); got != "only\n" {
		t.Errorf("内容 = %q", got)
	}
}

// TestWriteRejectsMissingContent は必須引数の検証を確認する。
func TestWriteRejectsMissingContent(t *testing.T) {
	execCtx := bashExec(t)
	result := runTool(t, tool.NewWrite(), execCtx, `{"path":"a.txt"}`)
	if !result.Failed {
		t.Fatalf("失敗になっていません: %+v", result)
	}
	if !strings.Contains(result.Text, "cannot unmarshal") && !strings.Contains(result.Text, "content") {
		t.Errorf("本文 = %q", result.Text)
	}
	if _, err := os.Stat(filepath.Join(execCtx.CWD, "a.txt")); err == nil {
		t.Error("引数不正なのにファイルが作られています")
	}
}
