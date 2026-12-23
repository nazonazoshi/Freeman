package tool_test

import (
	"fmt"
	"strings"
	"testing"

	"freeman/internal/tool"
)

// TestTruncateSuccessKeepsTail は A4 の規則（成功時は末尾 200 行）を確認する。
func TestTruncateSuccessKeepsTail(t *testing.T) {
	lines := make([]string, 0, 1000)
	for index := 1; index <= 1000; index++ {
		lines = append(lines, fmt.Sprintf("line %04d %s", index, strings.Repeat("x", 100)))
	}
	text := strings.Join(lines, "\n")

	got, truncated := tool.Truncate(text, tool.TruncateOptions{
		MaxChars: 40000,
		Success:  true,
		FullPath: "/home/u/.freeman/sessions/s1/outputs/1-1-bash.txt",
	})
	if !truncated {
		t.Fatal("切り詰められていません")
	}
	if len([]rune(got)) > 40000 {
		t.Errorf("文字数 = %d, want <= 40000", len([]rune(got)))
	}
	if !strings.Contains(got, "line 1000") {
		t.Error("末尾の行が残っていません")
	}
	if !strings.Contains(got, "…[truncated; full output: /home/u/.freeman/sessions/s1/outputs/1-1-bash.txt]") {
		t.Errorf("全文パスの表示がありません: %s", got)
	}
	if strings.Contains(got, "line 0001 ") {
		t.Error("先頭の行が残っています")
	}
	if tail := strings.Split(got, "\n"); len(tail) > 202 {
		t.Errorf("行数 = %d, want 200 行程度", len(tail))
	}
}

// TestTruncateFailureKeepsErrorContextAndTail は A5 の規則を確認する。
func TestTruncateFailureKeepsErrorContextAndTail(t *testing.T) {
	lines := make([]string, 0, 500)
	for index := 1; index <= 500; index++ {
		switch index {
		case 120:
			lines = append(lines, "--- FAIL: TestSomething (0.01s)")
		case 121:
			lines = append(lines, "    want 3, got 4")
		case 200:
			lines = append(lines, "panic: unexpected nil pointer")
		default:
			lines = append(lines, fmt.Sprintf("noise %03d %s", index, strings.Repeat("y", 60)))
		}
	}
	text := strings.Join(lines, "\n")

	got, truncated := tool.Truncate(text, tool.TruncateOptions{
		MaxChars: 4000,
		Success:  false,
		FullPath: "outputs/2-3-bash.txt",
	})
	if !truncated {
		t.Fatal("切り詰められていません")
	}
	if len([]rune(got)) > 4000 {
		t.Errorf("文字数 = %d, want <= 4000", len([]rune(got)))
	}
	for _, want := range []string{"FAIL: TestSomething", "want 3, got 4", "noise 117", "noise 123", "…[truncated; full output: outputs/2-3-bash.txt]"} {
		if !strings.Contains(got, want) {
			t.Errorf("本文に %q がありません: %s", want, got)
		}
	}
}

// TestTruncateWithinLimitIsUnchanged は上限内なら全文を返すことを確認する。
func TestTruncateWithinLimitIsUnchanged(t *testing.T) {
	text := "hello\nworld\n"
	got, truncated := tool.Truncate(text, tool.TruncateOptions{MaxChars: 100, Success: true, FullPath: "x"})
	if truncated || got != text {
		t.Fatalf("got = %q, truncated = %v", got, truncated)
	}
}

// TestTruncateFailureMergesOverlappingRanges は近接したエラー行の範囲統合を確認する。
func TestTruncateFailureMergesOverlappingRanges(t *testing.T) {
	lines := make([]string, 0, 300)
	for index := 1; index <= 300; index++ {
		if index >= 100 && index <= 104 {
			lines = append(lines, fmt.Sprintf("error %d", index))
			continue
		}
		lines = append(lines, fmt.Sprintf("line %d %s", index, strings.Repeat("z", 80)))
	}

	got, _ := tool.Truncate(strings.Join(lines, "\n"), tool.TruncateOptions{
		MaxChars: 3000,
		Success:  false,
		FullPath: "p",
	})
	if count := strings.Count(got, "…\n"); count > 1 {
		t.Errorf("範囲の統合に失敗しています（区切り %d 個）: %s", count, got)
	}
}
