package handler

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGitBranch は git リポジトリでないディレクトリと空文字列で空を返すことを確認する。
func TestGitBranch(t *testing.T) {
	if got := gitBranch(t.Context(), ""); got != "" {
		t.Fatalf("gitBranch(\"\") = %q, want \"\"", got)
	}
	if got := gitBranch(t.Context(), t.TempDir()); got != "" {
		t.Fatalf("gitBranch(non-repo) = %q, want \"\"", got)
	}
}

// TestGitBranchRepo は git リポジトリでは現在のブランチ名を返すことを確認する。
// git が無い環境ではスキップする。
func TestGitBranchRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git が無いためスキップする")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-m", "init")
	if got := gitBranch(t.Context(), dir); got != "main" {
		t.Fatalf("gitBranch(repo) = %q, want \"main\"", got)
	}
	// サブディレクトリからも解決できる。
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := gitBranch(t.Context(), sub); got != "main" {
		t.Fatalf("gitBranch(subdir) = %q, want \"main\"", got)
	}
}
