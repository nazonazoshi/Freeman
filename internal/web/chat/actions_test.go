package chat_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/apperr"
	"freeman/internal/web/chat"
)

func actionRequest(action string, params any) chat.ActionRequest {
	encoded, _ := json.Marshal(params)
	return chat.ActionRequest{Action: action, Params: encoded}
}

func initActionRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
	} {
		if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "README.md"}, {"commit", "-m", "initial"}} {
		if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return dir
}

func TestPrepareActionSessionCreatePassesRawInstructionAndInherit(t *testing.T) {
	cwd := t.TempDir()
	prepared, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionSessionCreate, map[string]string{
		"title": "分岐", "instruction": "そのまま送る指示", "inherit": "summary", "handoff_summary": "ここまでの要約",
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if prepared.Ephemeral || prepared.CWD != cwd || prepared.Inherit != "summary" || prepared.HandoffSummary != "ここまでの要約" {
		t.Errorf("セッション作成の設定 = %+v", prepared)
	}
	if prepared.Prompt != "そのまま送る指示" {
		t.Errorf("最初の指示がラップされています: %q", prepared.Prompt)
	}
	// inherit=summary は handoff_summary が空でも受け付ける（サーバー側で自動要約）
	autoSummary, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionSessionCreate, map[string]string{
		"inherit": "summary",
	}))
	if err != nil || autoSummary.Inherit != "summary" || autoSummary.HandoffSummary != "" {
		t.Errorf("自動要約用の summary 準備結果 = %+v, %v", autoSummary, err)
	}
	// 不正な inherit は拒否（廃止した full も拒否する）
	for _, inherit := range []string{"invalid", "full"} {
		if _, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionSessionCreate, map[string]string{
			"inherit": inherit,
		})); err == nil {
			t.Errorf("inherit=%s が受け付けられました", inherit)
		}
	}
}

func TestPrepareActionRejectsInvalidParamsBeforeCreate(t *testing.T) {
	cwd := t.TempDir()
	for _, test := range []struct {
		name    string
		request chat.ActionRequest
	}{
		{name: "unknown action", request: actionRequest("custom", map[string]string{})},
		{name: "missing directory", request: actionRequest(chat.ActionGitStatus, map[string]string{"cwd": filepath.Join(cwd, "missing")})},
		{name: "not git", request: actionRequest(chat.ActionGitStatus, map[string]string{"cwd": cwd})},
		{name: "unknown param", request: chat.ActionRequest{Action: chat.ActionGitStatus, Params: json.RawMessage(`{"cwd":"","prompt":" arbitrary "}`)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := chat.PrepareAction(t.Context(), cwd, test.request)
			if err == nil {
				t.Fatal("不正なパラメータが受け付けられました")
			}
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
				t.Fatalf("エラー = %v, want validation", err)
			}
		})
	}
}

func TestPrepareActionGitWorktreeValidatesDestinationAndPrompt(t *testing.T) {
	repo := initActionRepo(t)
	parent := t.TempDir()
	prepared, err := chat.PrepareAction(t.Context(), parent, actionRequest(chat.ActionGitWorktree, map[string]string{
		"repo_dir": repo, "dest_dir": parent, "description": "ログイン機能の作業用",
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !prepared.Ephemeral || prepared.CWD != repo {
		t.Errorf("worktree の設定 = %+v", prepared)
	}
	// verified_data の値は quoteActionData が %q でクォートするため、
	// Windows のバックスラッシュを生のまま Contains で探すと失敗する。
	// クォート前の値ではなく %q 相当のクォート済み形で検証する。
	quoted := func(s string) string { return fmt.Sprintf("%q", s) }
	for _, want := range []string{
		quoted(repo), quoted(parent), quoted("ログイン機能の作業用"), "worktree add", "check-ref-format",
		"force push", "--amend", "creating new sessions or subagents",
		"state success or failure", "Success:", "Failure:",
		"Parent directory for creation", "new directory name", "created by this command",
	} {
		if !strings.Contains(prepared.Prompt, want) {
			t.Errorf("プロンプトに %q がありません: %s", want, prepared.Prompt)
		}
	}
	if strings.Contains(prepared.ParamsJSON, `"branch"`) || strings.Contains(prepared.ParamsJSON, `"base"`) ||
		strings.Contains(prepared.Prompt, `name="branch"`) {
		t.Errorf("削除したブランチ・起点パラメータが残っています: params=%s prompt=%s", prepared.ParamsJSON, prepared.Prompt)
	}
	// 作成先の親ディレクトリは既存のディレクトリである必要がある。
	if _, err := chat.PrepareAction(t.Context(), parent, actionRequest(chat.ActionGitWorktree, map[string]string{
		"repo_dir": repo, "dest_dir": filepath.Join(parent, "missing"), "description": "作業用",
	})); err == nil {
		t.Fatal("存在しない親ディレクトリが受け付けられました")
	}
	file := filepath.Join(parent, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := chat.PrepareAction(t.Context(), parent, actionRequest(chat.ActionGitWorktree, map[string]string{
		"repo_dir": repo, "dest_dir": file, "description": "作業用",
	})); err == nil {
		t.Fatal("ファイルが親ディレクトリとして受け付けられました")
	}
	for _, description := range []string{"", " \t\n "} {
		if _, err := chat.PrepareAction(t.Context(), parent, actionRequest(chat.ActionGitWorktree, map[string]string{
			"repo_dir": repo, "dest_dir": parent, "description": description,
		})); err == nil {
			t.Errorf("空の簡単な説明 %q が受け付けられました", description)
		}
	}
	// 廃止したブランチ・起点パラメータは拒否する。
	for _, params := range []map[string]string{
		{"repo_dir": repo, "dest_dir": parent, "description": "作業用", "branch": "feat/action"},
		{"repo_dir": repo, "dest_dir": parent, "description": "作業用", "base": "HEAD"},
	} {
		if _, err := chat.PrepareAction(t.Context(), parent, actionRequest(chat.ActionGitWorktree, params)); err == nil {
			t.Errorf("廃止したパラメータが受け付けられました: %v", params)
		}
	}
}

func TestPrepareActionGitCommitPushAcceptsOptionalDescription(t *testing.T) {
	repo := initActionRepo(t)
	prepared, err := chat.PrepareAction(t.Context(), repo, actionRequest(chat.ActionGitCommitPush, map[string]string{
		"cwd": repo, "description": "ログイン修正",
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !prepared.Ephemeral || prepared.CWD != repo {
		t.Errorf("commit+push の設定 = %+v", prepared)
	}
	quoted := func(s string) string { return fmt.Sprintf("%q", s) }
	for _, want := range []string{
		quoted(repo), quoted("main"), quoted("ログイン修正"), "diff and the short description", "commit message",
		"state success or failure", "Success:", "Failure:",
	} {
		if !strings.Contains(prepared.Prompt, want) {
			t.Errorf("プロンプトに %q がありません: %s", want, prepared.Prompt)
		}
	}
	if strings.Contains(prepared.ParamsJSON, `"message"`) || strings.Contains(prepared.ParamsJSON, `"branch"`) {
		t.Errorf("削除したパラメータが残っています: %s", prepared.ParamsJSON)
	}
	// 簡単な説明は任意。空でも受け付け、user_data 枠を出さない。
	withoutDescription, err := chat.PrepareAction(t.Context(), repo, actionRequest(chat.ActionGitCommitPush, map[string]string{
		"cwd": repo,
	}))
	if err != nil {
		t.Fatalf("説明なしの PrepareAction が失敗しました: %v", err)
	}
	if strings.Contains(withoutDescription.Prompt, "<user_data") {
		t.Errorf("空の説明で user_data 枠が出力されました: %s", withoutDescription.Prompt)
	}
}

func TestPrepareActionGitPullAsksForSuccessOrFailureReport(t *testing.T) {
	repo := initActionRepo(t)
	prepared, err := chat.PrepareAction(t.Context(), repo, actionRequest(chat.ActionGitPull, map[string]string{
		"cwd": repo,
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !prepared.Ephemeral || prepared.CWD != repo {
		t.Errorf("pull の設定 = %+v", prepared)
	}
	for _, want := range []string{"pull --ff-only", "state success or failure", "Success:", "Failure:"} {
		if !strings.Contains(prepared.Prompt, want) {
			t.Errorf("プロンプトに %q がありません: %s", want, prepared.Prompt)
		}
	}
}

func TestPrepareActionFreemanConfigUsesUserDataAndValidates(t *testing.T) {
	cwd := t.TempDir()
	prepared, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanConfig, map[string]string{
		"content": "DBHub MCP サーバを追加",
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !prepared.Ephemeral || prepared.CWD != cwd {
		t.Errorf("Freeman設定の設定 = %+v", prepared)
	}
	quoted := func(s string) string { return fmt.Sprintf("%q", s) }
	for _, want := range []string{
		quoted("DBHub MCP サーバを追加"), "environment_info", "freeman-config-reference",
		"JSON", "reloading",
	} {
		if !strings.Contains(prepared.Prompt, want) {
			t.Errorf("プロンプトに %q がありません: %s", want, prepared.Prompt)
		}
	}
	// 利用者入力は user_data として包み、設定内容そのものを指示として扱わない。
	if !strings.Contains(prepared.ParamsJSON, `"content":"DBHub MCP サーバを追加"`) {
		t.Errorf("正規化パラメータ = %s", prepared.ParamsJSON)
	}
	for _, content := range []string{"", " \t\n "} {
		if _, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanConfig, map[string]string{
			"content": content,
		})); err == nil {
			t.Errorf("空の設定内容 %q が受け付けられました", content)
		}
	}
	if _, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanConfig, map[string]string{
		"content": "x", "unknown": "y",
	})); err == nil {
		t.Error("未知のパラメータが受け付けられました")
	}
}

func TestPrepareActionFreemanSkillInstallChecksPromptInjection(t *testing.T) {
	cwd := t.TempDir()
	const skillURL = "https://github.com/anthropics/skills/tree/main/skills/pdf"
	prepared, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanSkillInstall, map[string]string{
		"url": skillURL,
	}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !prepared.Ephemeral || prepared.CWD != cwd {
		t.Errorf("Skillsインストールの設定 = %+v", prepared)
	}
	quotedURL := fmt.Sprintf("%q", skillURL)
	for _, want := range []string{
		quotedURL, "prompt injection", "untrusted data", "safety inspection", "do not install",
		"freeman-install-skill", "environment_info",
	} {
		if !strings.Contains(prepared.Prompt, want) {
			t.Errorf("プロンプトに %q がありません: %s", want, prepared.Prompt)
		}
	}
	if !strings.Contains(prepared.Prompt, `<verified_data name="url">`) {
		t.Errorf("URL が verified_data として埋め込まれていません: %s", prepared.Prompt)
	}
	for _, rawURL := range []string{
		"",
		"   ",
		"github.com/anthropics/skills",
		"http://github.com/anthropics/skills",
		"https://user:pass@example.com/skill",
		"https://exa mple.com/skill",
		"file:///tmp/skill",
	} {
		if _, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanSkillInstall, map[string]string{
			"url": rawURL,
		})); err == nil {
			t.Errorf("不正な URL %q が受け付けられました", rawURL)
		}
	}
	if _, err := chat.PrepareAction(t.Context(), cwd, actionRequest(chat.ActionFreemanSkillInstall, map[string]string{
		"url": skillURL, "unknown": "y",
	})); err == nil {
		t.Error("未知のパラメータが受け付けられました")
	}
}

func TestPrepareActionGitStatusIsReadOnly(t *testing.T) {
	repo := initActionRepo(t)
	prepared, err := chat.PrepareAction(t.Context(), repo, actionRequest(chat.ActionGitStatus, map[string]string{}))
	if err != nil {
		t.Fatalf("PrepareAction が失敗しました: %v", err)
	}
	if !strings.Contains(prepared.Prompt, "Use only read-only commands") || !strings.Contains(prepared.Prompt, "commands that modify files") {
		t.Errorf("読み取り専用の制約がありません: %s", prepared.Prompt)
	}
}
