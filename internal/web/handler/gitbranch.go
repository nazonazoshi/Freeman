package handler

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// gitBranch は cwd の git ブランチ名を返す。
// git リポジトリでない・git が無い・タイムアウト時は空文字（画面では行を隠す）。
func gitBranch(ctx context.Context, cwd string) string {
	if cwd == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// -C で cwd 配下（サブディレクトリ・worktree でも）正しく解決できる。
	out, err := exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	b := strings.TrimSpace(string(out))
	if b == "HEAD" { // detached HEAD のときは短いコミットハッシュを出す
		out, err = exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--short", "HEAD").Output()
		if err != nil {
			return ""
		}
		if s := strings.TrimSpace(string(out)); s != "" {
			return "HEAD@" + s
		}
		return ""
	}
	return b
}
