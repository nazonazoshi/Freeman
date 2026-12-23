package agent_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// TestEnvironmentInfoSearchInvoke は environment_info が agent.New の共通経路で
// tool_search → tool_invoke で辿れることと、公開一覧に載らないことを確認する。
func TestEnvironmentInfoSearchInvoke(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", searchCall("call_1", "FREEMAN_HOME skills install"))
	f.toolStep("", invokeCall("call_2", tool.EnvironmentInfoName, `{}`))
	f.textStep("環境を確認しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "スキルをインストールする前にホームを確認して")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied (Error: %s)", outcome.Status, outcome.Error)
	}

	// 公開一覧（tools 配列）に載っていないこと。
	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("モデルリクエストがありません")
	}
	for _, name := range toolNames(requests[0].Tools) {
		if name == tool.EnvironmentInfoName {
			t.Fatalf("environment_info が公開一覧に載っています: %v", toolNames(requests[0].Tools))
		}
	}
	if got, want := toolNames(requests[0].Tools), []string{"bash", "edit", "write", "tool_search", "tool_invoke"}; !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}

	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 2 {
		t.Fatalf("ツール結果数 = %d, want 2", len(results))
	}
	if !strings.Contains(results[0].Content.Text(), tool.EnvironmentInfoName) {
		t.Errorf("tool_search の結果に environment_info がありません: %s", results[0].Content.Text())
	}
	text := results[1].Content.Text()
	for _, want := range []string{
		"FREEMAN_HOME: " + f.home,
		"skills_dir: " + filepath.Join(f.home, "skills"),
		"config_path: " + f.cfg.ConfigPath,
		"sessions_dir: " + filepath.Join(f.home, "sessions"),
		"db_path: " + f.cfg.DB.Path,
		"mcp_cache_file: " + f.cfg.MCP.CacheFile,
		"cwd: " + f.cwd,
		"platform: ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("environment_info の結果に %q がありません:\n%s", want, text)
		}
	}
}

// TestEnvironmentInfoDirectRejected は environment_info の直接実行が拒否されることを確認する。
func TestEnvironmentInfoDirectRejected(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", transcript.ToolCall{
		ID:   "call_1",
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      tool.EnvironmentInfoName,
			Arguments: `{}`,
		},
	})
	f.textStep("invoke 経由で呼び直しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "ホームを確認して")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied (Error: %s)", outcome.Status, outcome.Error)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 {
		t.Fatalf("ツール結果数 = %d, want 1", len(results))
	}
	text := results[0].Content.Text()
	if !strings.HasPrefix(text, "ERROR: ") || !strings.Contains(text, "must be invoked via tool_invoke") {
		t.Errorf("直接実行は invoke-only の拒否文言で失敗する想定です: %s", text)
	}
}
