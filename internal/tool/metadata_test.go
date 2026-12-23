package tool_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// legacyResult は Outcome の従来の項目だけで Result を組み立てる。
// 追加した実行メタデータ（Target / Via / Origin / SearchHits）はゼロ値のままになる。
func legacyResult(outcome tool.Outcome) tool.Result {
	return tool.Result{Text: outcome.Text, ExitCode: outcome.ExitCode, Failed: outcome.Failed}
}

// assertNoInvocationMetadata は実行メタデータがゼロ値であることを確認する（A-TS-16）。
func assertNoInvocationMetadata(t *testing.T, result tool.Result) {
	t.Helper()
	if result.Target != "" || result.Via != "" || len(result.SearchHits) != 0 {
		t.Errorf("実行メタデータが入っています: target=%q via=%q search_hits=%v",
			result.Target, result.Via, result.SearchHits)
	}
	if result.Origin != (tool.Origin{}) {
		t.Errorf("Origin が入っています: %+v", result.Origin)
	}
}

// TestRegistryResultMatchesLegacyFields は A-TS-16 の契約を確認する。
//
// 追加項目がゼロ値のとき、Registry の結果は従来の項目だけを写した値と完全に一致する。
// agent はこの Result からトレースと SSE 用のデータを作るため、差分があれば退行になる。
func TestRegistryResultMatchesLegacyFields(t *testing.T) {
	registry := newRegistry(t)
	execCtx := bashExec(t)

	file := filepath.Join(execCtx.CWD, "note.txt")
	if err := os.WriteFile(file, []byte("一行目\n二行目\n"), 0o600); err != nil {
		t.Fatalf("ファイルの作成に失敗しました: %v", err)
	}
	tests := []struct {
		name      string
		toolName  string
		arguments string
		// reset は直接実行のあと Registry 実行の前に状態を戻す。
		reset func()
	}{
		{name: "bash 成功", toolName: "bash", arguments: `{"command":"echo hi","description":"確認"}`},
		{name: "bash 失敗", toolName: "bash", arguments: `{"command":"exit 3","description":"確認"}`},
		{
			name:      "edit",
			toolName:  "edit",
			arguments: `{"path":"note.txt","old_text":"二行目","new_text":"二行目を変更"}`,
		},
		{
			name:      "write",
			toolName:  "write",
			arguments: `{"path":"created.txt","content":"本文\n"}`,
			// 2 回目の実行が「上書き」にならないよう、直接実行の結果を消す。
			reset: func() { _ = os.Remove(filepath.Join(execCtx.CWD, "created.txt")) },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item, ok := registry.Lookup(test.toolName)
			if !ok {
				t.Fatalf("%s が登録されていません", test.toolName)
			}
			outcome, err := item.Execute(t.Context(), []byte(test.arguments), execCtx)
			if err != nil {
				t.Fatalf("ツールの実行に失敗しました: %v", err)
			}
			if test.reset != nil {
				test.reset()
			}
			result, err := registry.Execute(t.Context(), test.toolName, test.arguments, execCtx)
			if err != nil {
				t.Fatalf("Registry の実行に失敗しました: %v", err)
			}
			assertNoInvocationMetadata(t, result)
			if want := legacyResult(outcome); !reflect.DeepEqual(result, want) {
				t.Errorf("結果 = %+v, want %+v", result, want)
			}
		})
	}
}

// TestRegistryTruncatedResultKeepsMetadataZero は切り詰めてもメタデータがゼロ値のまま
// であることを確認する（A-TS-16）。
func TestRegistryTruncatedResultKeepsMetadataZero(t *testing.T) {
	registry := newRegistry(t)
	execCtx := bashExec(t)
	execCtx.OutputMaxChars = 200

	result, err := registry.Execute(t.Context(), "bash",
		`{"command":`+quoteJSONForToolTest(testutil.ToolHelperCommand("seq", "500"))+`,"description":"大量出力"}`, execCtx)
	if err != nil {
		t.Fatalf("実行に失敗しました: %v", err)
	}
	if !result.Truncated || result.FullOutputPath == "" {
		t.Fatalf("切り詰められていません: %+v", result)
	}
	assertNoInvocationMetadata(t, result)
}
