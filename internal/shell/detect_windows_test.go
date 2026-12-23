//go:build windows

package shell_test

import (
	"os"
	"testing"

	"freeman/internal/shell"
)

// TestDetectGitBashFindsMSYS は Git Bash の検出が WSL ではなく Git for Windows を
// 選ぶことを確認する。Git Bash が無い環境では検出されないことだけを確かめる。
func TestDetectGitBashFindsMSYS(t *testing.T) {
	t.Parallel()
	path, ok := shell.DetectGitBash()
	if !ok {
		t.Skip("Git Bash が見つかりません")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("検出したパスが存在しません: %s: %v", path, err)
	}
	if shell.IsWSLPath(path) {
		t.Fatalf("WSL の bash を選んでいます: %s", path)
	}
}

// TestResolveBashUsesGitBash は agent.shell=bash が Git Bash の実行ファイルに
// 解決されることを確認する。
func TestResolveBashUsesGitBash(t *testing.T) {
	t.Parallel()
	if _, ok := shell.DetectGitBash(); !ok {
		t.Skip("Git Bash が見つかりません")
	}
	spec, err := shell.Resolve("bash")
	if err != nil {
		t.Fatalf("Resolve が失敗しました: %v", err)
	}
	if spec.Kind != shell.KindBash {
		t.Fatalf("Kind = %q, want bash", spec.Kind)
	}
	if spec.Path == "" {
		t.Fatalf("Git Bash のパスが解決されていません")
	}
	if shell.IsWSLPath(spec.Path) {
		t.Fatalf("WSL の bash を選んでいます: %s", spec.Path)
	}
}

// TestResolveEmptyPrefersGitBash は agent.shell が空のとき、Git Bash があれば
// それを使い、無ければ cmd にフォールバックすることを確認する。
func TestResolveEmptyPrefersGitBash(t *testing.T) {
	t.Parallel()
	spec, err := shell.Resolve("")
	if err != nil {
		t.Fatalf("Resolve が失敗しました: %v", err)
	}
	path, ok := shell.DetectGitBash()
	if ok {
		if spec.Kind != shell.KindBash {
			t.Fatalf("Kind = %q, want bash", spec.Kind)
		}
		if spec.Path != path {
			t.Errorf("Path = %q, want %q", spec.Path, path)
		}
		return
	}
	if spec.Kind != shell.KindCmd {
		t.Fatalf("Git Bash が無いときの Kind = %q, want cmd", spec.Kind)
	}
}

// TestResolveRejectsMissingExecutable は存在しないフルパスを断ることを確認する。
func TestResolveRejectsMissingExecutable(t *testing.T) {
	t.Parallel()
	if _, err := shell.Resolve(`C:\no\such\dir\bash.exe`); err == nil {
		t.Fatal("存在しないパスが解決されました")
	}
}
