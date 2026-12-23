// Package shell は bash ツールが使うシェルの設定値と実行ファイルを解決する。
//
// agent.shell の値は次の 3 通りを受ける。
//   - 空: OS の既定（Unix は bash、Windows は Git Bash があればそれ、無ければ cmd.exe）
//   - bash / cmd / powershell / pwsh: 名前で解決する（Windows の bash は Git Bash）
//   - フルパス: その実行ファイルをそのまま使う
package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// 名前で指定できるシェル。
const (
	// Bash は bash。Unix は bash、Windows は Git Bash を指す。
	Bash = "bash"
	// Cmd は cmd.exe（Windows のみ）。
	Cmd = "cmd"
	// PowerShell は Windows PowerShell（powershell.exe、Windows のみ）。
	PowerShell = "powershell"
	// Pwsh は PowerShell 7 以降（pwsh、Windows のみ）。
	Pwsh = "pwsh"
)

// Kind は解決したシェルの種類。
type Kind string

// 解決できるシェルの種類。
const (
	KindBash       Kind = "bash"
	KindCmd        Kind = "cmd"
	KindPowerShell Kind = "powershell"
	KindPwsh       Kind = "pwsh"
)

// Spec は解決したシェル。
type Spec struct {
	// Kind はシェルの種類。
	Kind Kind
	// Path は実行ファイルのパス。空なら PATH 上の名前で起動する。
	Path string
}

// Command はコマンドを実行するための引数を返す（実行ファイル名を除く）。
//
// bash は -c だけを使い -l は付けない。-l を付けると /etc/profile がカレント
// ディレクトリをホームへ戻すことがあり、cmd.Dir の指定が無視されるため。
func (s Spec) Command(command string) []string {
	switch s.Kind {
	case KindBash:
		return []string{"-c", command}
	case KindPowerShell, KindPwsh:
		return []string{"-NoProfile", "-NonInteractive", "-Command", command}
	default:
		return []string{"/S", "/C", command}
	}
}

// Label はツール説明に出す呼び出し形式を返す。
func (s Spec) Label() string {
	switch s.Kind {
	case KindBash:
		return "bash -c"
	case KindPowerShell:
		return "powershell -Command"
	case KindPwsh:
		return "pwsh -Command"
	default:
		return "cmd.exe /C"
	}
}

// Executable は起動する実行ファイル名を返す。Path があればそれを優先する。
func (s Spec) Executable() string {
	if s.Path != "" {
		return s.Path
	}
	switch s.Kind {
	case KindBash:
		return "bash"
	case KindPowerShell:
		return "powershell.exe"
	case KindPwsh:
		return "pwsh"
	default:
		// cmd.exe は COMSPEC の指す先を使う。PATH に無い環境（Git Bash から
		// 起動したときなど）でも確実に見つけるため。
		if comspec := strings.Trim(os.Getenv("COMSPEC"), `"`); comspec != "" {
			return comspec
		}
		return "cmd.exe"
	}
}

// Default は OS の既定のシェルを返す。
func Default() Spec {
	if runtime.GOOS == "windows" {
		return Spec{Kind: KindCmd}
	}
	return Spec{Kind: KindBash}
}

// Validate は agent.shell の値を検証する。
func Validate(value string) error {
	_, err := Parse(value)
	return err
}

// Parse は agent.shell の値を特別な検出なしで解決する。
//
// 名前として解釈できない値はフルパスの指定とみなし、拡張子から種類を決める。
// Git Bash の検出は行わない（Resolve を使う）。
func Parse(value string) (Spec, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return Default(), nil
	}
	if isWindowsOnlyName(value) && runtime.GOOS != "windows" {
		return Spec{}, fmt.Errorf("agent.shell に %q は指定できません（Windows 専用です）", value)
	}
	switch strings.ToLower(value) {
	case Bash:
		return Spec{Kind: KindBash}, nil
	case Cmd:
		return Spec{Kind: KindCmd}, nil
	case PowerShell:
		return Spec{Kind: KindPowerShell}, nil
	case Pwsh:
		return Spec{Kind: KindPwsh}, nil
	}
	if !filepath.IsAbs(value) {
		return Spec{}, fmt.Errorf("agent.shell は bash / cmd / powershell / pwsh か実行ファイルのフルパスで指定してください: %q", value)
	}
	return fromPath(value), nil
}

// isWindowsOnlyName は Windows 専用のシェル名かを返す。
func isWindowsOnlyName(value string) bool {
	switch strings.ToLower(value) {
	case Cmd, PowerShell, Pwsh:
		return true
	}
	return false
}

// fromPath はフルパスから種類を決める。名前が手がかりにならないときは bash とみなす。
func fromPath(path string) Spec {
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	var kind Kind
	switch name {
	case "cmd":
		kind = KindCmd
	case "powershell":
		kind = KindPowerShell
	case "pwsh":
		kind = KindPwsh
	default:
		kind = KindBash
	}
	return Spec{Kind: kind, Path: path}
}
