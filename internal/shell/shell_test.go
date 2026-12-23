package shell_test

import (
	"runtime"
	"strings"
	"testing"

	"freeman/internal/shell"
)

// TestDefaultFollowsOS は既定のシェルが OS で決まることを確認する。
func TestDefaultFollowsOS(t *testing.T) {
	t.Parallel()
	spec := shell.Default()
	if runtime.GOOS == "windows" {
		if spec.Kind != shell.KindCmd {
			t.Fatalf("Windows の既定 = %q, want cmd", spec.Kind)
		}
		if got := strings.Join(spec.Command("dir"), " "); got != "/S /C dir" {
			t.Errorf("cmd の引数 = %q", got)
		}
		if spec.Label() != "cmd.exe /C" {
			t.Errorf("ラベル = %q", spec.Label())
		}
		return
	}
	if spec.Kind != shell.KindBash {
		t.Fatalf("Unix の既定 = %q, want bash", spec.Kind)
	}
	if got := strings.Join(spec.Command("ls"), " "); got != "-c ls" {
		t.Errorf("bash の引数 = %q", got)
	}
}

// TestParseAcceptsNamesAndPaths は名前とフルパスの指定を解決できることを確認する。
func TestParseAcceptsNamesAndPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		value    string
		wantKind shell.Kind
		wantPath bool
		skipWin  bool
		skipUnix bool
	}{
		{name: "空は既定", value: "", wantKind: shell.Default().Kind},
		{name: "bash", value: "bash", wantKind: shell.KindBash},
		{name: "前後の空白", value: "  bash  ", wantKind: shell.KindBash},
		{name: "大文字", value: "BASH", wantKind: shell.KindBash},
		{name: "cmd は Windows のみ", value: "cmd", wantKind: shell.KindCmd, skipUnix: true},
		{name: "powershell は Windows のみ", value: "powershell", wantKind: shell.KindPowerShell, skipUnix: true},
		{name: "pwsh は Windows のみ", value: "pwsh", wantKind: shell.KindPwsh, skipUnix: true},
		{name: "bash のフルパス", value: absPath("bash"), wantKind: shell.KindBash, wantPath: true},
		{name: "cmd のフルパス", value: absPath("cmd.exe"), wantKind: shell.KindCmd, wantPath: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.skipWin && runtime.GOOS == "windows" {
				t.Skip("Unix 専用の検証")
			}
			if test.skipUnix && runtime.GOOS != "windows" {
				t.Skip("Windows 専用の検証")
			}
			spec, err := shell.Parse(test.value)
			if err != nil {
				t.Fatalf("Parse(%q) が失敗しました: %v", test.value, err)
			}
			if spec.Kind != test.wantKind {
				t.Errorf("Kind = %q, want %q", spec.Kind, test.wantKind)
			}
			if gotPath := spec.Path != ""; gotPath != test.wantPath {
				t.Errorf("Path = %q, wantPath %v", spec.Path, test.wantPath)
			}
		})
	}
}

// TestParseRejectsInvalidValues は不正な値を断ることを確認する。
func TestParseRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value string
	}{
		{name: "名前でもパスでもない", value: "zsh"},
		{name: "相対パス", value: `bin\bash.exe`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := shell.Parse(test.value); err == nil {
				t.Fatalf("Parse(%q) が成功しました", test.value)
			}
			if err := shell.Validate(test.value); err == nil {
				t.Fatalf("Validate(%q) が成功しました", test.value)
			}
		})
	}
}

// TestParseRejectsWindowsOnlyNamesOnUnix は Unix で cmd 系の名前を断ることを確認する。
func TestParseRejectsWindowsOnlyNamesOnUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix 専用の検証")
	}
	for _, value := range []string{"cmd", "powershell", "pwsh"} {
		if _, err := shell.Parse(value); err == nil {
			t.Errorf("Parse(%q) が成功しました", value)
		}
	}
}

// TestCommandAvoidsLoginShell は bash に -l を付けないことを確認する。
//
// -l は /etc/profile 経由でカレントディレクトリをホームへ戻すことがあり、
// cmd.Dir の指定が無視される。
func TestCommandAvoidsLoginShell(t *testing.T) {
	t.Parallel()
	spec := shell.Spec{Kind: shell.KindBash}
	for _, arg := range spec.Command("pwd") {
		if strings.HasPrefix(arg, "-") && strings.Contains(arg, "l") && arg != "-c" {
			t.Fatalf("ログインシェルの引数が含まれています: %q", arg)
		}
	}
}

// absPath は OS に合った絶対パスの例を返す。
func absPath(name string) string {
	if runtime.GOOS == "windows" {
		return `C:\Program Files\Git\bin\` + name
	}
	return "/usr/bin/" + name
}
