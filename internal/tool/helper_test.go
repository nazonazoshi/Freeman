package tool_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// runTool はツールを 1 回実行し、結果を返す。実装上のエラーはテスト失敗にする。
func runTool(t *testing.T, item tool.Tool, execCtx tool.ExecContext, arguments string) tool.Result {
	t.Helper()
	outcome, err := item.Execute(t.Context(), []byte(arguments), execCtx)
	if err != nil {
		t.Fatalf("%s の実行に失敗しました: %v", item.Definition().Name, err)
	}
	return tool.Result{Text: outcome.Text, ExitCode: outcome.ExitCode, Failed: outcome.Failed}
}

// TestMain はツール実行ヘルパーのモードだけを処理し、通常は通常のテストを走らせる。
func TestMain(m *testing.M) {
	if testutil.RunToolHelper(os.Args[1:]) {
		return
	}
	os.Exit(m.Run())
}

// parsePID は "12345" を PID へ変換する。
func parsePID(t *testing.T, text string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		t.Fatalf("PID を解析できませんでした: %q: %v", text, err)
	}
	return pid
}

// waitProcessGone はプロセスが消えるまで最大 5 秒待つ。
func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	gone := testutil.EventuallyWithin(5*time.Second, func() bool {
		return !testutil.ProcessAlive(pid)
	})
	if !gone {
		t.Fatalf("孤児プロセスが残っています: pid=%d", pid)
	}
}
