package agent_test

import (
	"slices"
	"strings"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/session"
)

// TestCompactContextSearchInvoke は compact_context が agent.New の共通経路で
// tool_search → tool_invoke で辿れることと、公開一覧に載らないことを確認する。
func TestCompactContextSearchInvoke(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", searchCall("call_1", "compact_context"))
	f.toolStep("", invokeCall("call_2", session.CompactContextName, `{}`))
	f.textStep("コンテキスト圧縮の結果を確認しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "フェーズ区切りなのでコンテキストを整理して")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied (Error: %s)", outcome.Status, outcome.Error)
	}

	// 公開一覧（tools 配列）に載っていないこと。
	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("モデルリクエストがありません")
	}
	for _, name := range toolNames(requests[0].Tools) {
		if name == session.CompactContextName {
			t.Fatalf("compact_context が公開一覧に載っています: %v", toolNames(requests[0].Tools))
		}
	}
	if got, want := toolNames(requests[0].Tools), []string{"bash", "edit", "write", "tool_search", "tool_invoke"}; !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}

	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 2 {
		t.Fatalf("ツール結果数 = %d, want 2", len(results))
	}
	if !strings.Contains(results[0].Content.Text(), session.CompactContextName) {
		t.Errorf("tool_search の結果に compact_context がありません: %s", results[0].Content.Text())
	}
	text := results[1].Content.Text()
	if strings.HasPrefix(text, "ERROR:") {
		t.Errorf("compact_context の実行が失敗しました: %s", text)
	}
	if !strings.Contains(text, "スキップしました") {
		t.Errorf("対象なしのスキップ案内が返っていません: %s", text)
	}
}
