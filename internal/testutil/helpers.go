package testutil

import (
	"io/fs"
	"os"
	"runtime"
	"testing"

	"freeman/internal/proc"
)

// PermissionsEnforced はファイル権限の検査が意味を持つ OS かを返す。
// Windows の FileMode は読み取り専用属性しか表さず、0600 の検査は意味を持たない。
func PermissionsEnforced() bool {
	return runtime.GOOS != "windows"
}

// AssertFileMode は path の権限を確かめる。Windows では権限の検査を省略する。
//
// os.FileMode の Perm() は Windows では 0666 / 0444 程度しか返さず、
// 0600 などの指定は再現されない。
func AssertFileMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	if !PermissionsEnforced() {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("ファイルがありません: %s: %v", path, err)
		}
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("権限を確認できませんでした: %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s の権限 = %04o, want %04o", path, got, want)
	}
}

// ProcessAlive は PID のプロセスが生存しているかを返す。
func ProcessAlive(pid int) bool { return proc.Alive(pid) }

// ProcessGroupAlive はプロセスグループ（Windows は root のプロセス）が生存しているかを返す。
func ProcessGroupAlive(pid int) bool { return proc.GroupAlive(pid) }

// SetUserHome はユーザーのホームディレクトリを dir へ向ける。
// Unix は HOME、Windows は USERPROFILE を見るため、両方を設定する。
func SetUserHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}
