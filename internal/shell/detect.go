package shell

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// probeTimeout は検出時に uname を実行するときのタイムアウト。
//
// WSL の bash.exe を誤って起動すると、WSL の起動待ちで数秒固まることがある。
// System32 配下は先に除外するが、それでも別の場所の WSL ラッパーを掴む可能性は
// 残るため、実行にも上限を付ける。
const probeTimeout = 2 * time.Second

// windowsGitBashCandidates は Windows で Git Bash を探す候補（相対順に優先）。
//
// Git\bin\bash.exe はラッパーで環境変数を整えてくれるため、本体の
// Git\usr\bin\bash.exe より優先する。
var windowsGitBashCandidates = []string{
	`C:\Program Files\Git\bin\bash.exe`,
	`C:\Program Files (x86)\Git\bin\bash.exe`,
	`C:\Program Files\Git\usr\bin\bash.exe`,
	`C:\Program Files (x86)\Git\usr\bin\bash.exe`,
}

// Resolve は agent.shell の値を解決する。
//
// 空の Windows では Git Bash を探し、見つかればそれを使い、無ければ cmd にする。
// "bash" を指定した Windows では Git Bash の実行ファイルを探し、見つからなければ
// PATH 上の bash に任せる。名前の指定で見つからないシェルはエラーにする。
func Resolve(value string) (Spec, error) {
	spec, err := Parse(value)
	if err != nil {
		return Spec{}, err
	}
	if strings.TrimSpace(value) == "" {
		// 既定は OS 任せだが、Windows は Git Bash があればそちらを優先する。
		// 設定ファイルには書かず、起動のたびに検出する（後から Git Bash を
		// 入れても次の起動で反映される）。
		if spec.Kind == KindCmd && isWindows() {
			if path, ok := DetectGitBash(); ok {
				return Spec{Kind: KindBash, Path: path}, nil
			}
		}
		return spec, nil
	}
	if spec.Kind == KindBash && spec.Path == "" && isWindows() {
		path, ok := DetectGitBash()
		if !ok {
			return Spec{}, cannotFind(KindBash)
		}
		spec.Path = path
	}
	if !onPath(spec.Executable()) {
		return Spec{}, cannotFind(spec.Kind)
	}
	return spec, nil
}

// DetectGitBash は Git Bash の bash.exe を探す。
//
// PATH 上の bash（WSL の System32\bash.exe など）は使わない。Git for Windows
// のインストール先を順に見て、uname -s が MINGW / MSYS を返すものだけを採る。
func DetectGitBash() (string, bool) {
	var candidates []string
	candidates = append(candidates, windowsGitBashCandidates...)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if path := filepath.Join(dir, "bash.exe"); path != "" {
			candidates = append(candidates, path)
		}
	}
	seen := make(map[string]struct{}, len(candidates))
	for _, path := range candidates {
		key := strings.ToLower(path)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if !isGitBash(path) {
			continue
		}
		return path, true
	}
	return "", false
}

// isGitBash は path が Git Bash（MSYS / MINGW）かを uname -s で確かめる。
//
// WSL の bash.exe を起動しないよう、System32 配下と WindowsApps 配下はパス名で
// 先に除外する。実行自体にも probeTimeout の上限を付ける。
func isGitBash(path string) bool {
	if _, err := os.Stat(path); err != nil {
		return false
	}
	if IsWSLPath(path) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-c", "uname -s")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	system := strings.ToUpper(string(out))
	return strings.Contains(system, "MINGW") || strings.Contains(system, "MSYS")
}

// IsWSLPath は WSL の bash.exe がありそうなパスかを返す。
func IsWSLPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	return strings.Contains(lower, "windowsapps") ||
		strings.HasSuffix(lower, "windows/system32/bash.exe")
}

// onPath は name が PATH 上にあるかを返す。
func onPath(name string) bool {
	if filepath.IsAbs(name) {
		_, err := os.Stat(name)
		return err == nil
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// cannotFind はシェルが見つからないときのエラーを返す。
func cannotFind(kind Kind) error {
	if kind == KindBash && isWindows() {
		return &NotFoundError{Kind: kind, Hint: "Git for Windows をインストールするか、agent.shell に bash.exe のフルパスを指定してください"}
	}
	return &NotFoundError{Kind: kind}
}

// NotFoundError は指定されたシェルが見つからないことを表す。
type NotFoundError struct {
	// Kind は見つからなかったシェルの種類。
	Kind Kind
	// Hint は利用者向けの補足。
	Hint string
}

// Error はエラーメッセージを返す。
func (e *NotFoundError) Error() string {
	msg := "シェルが見つかりません: " + string(e.Kind)
	if e.Hint != "" {
		msg += "（" + e.Hint + "）"
	}
	return msg
}
