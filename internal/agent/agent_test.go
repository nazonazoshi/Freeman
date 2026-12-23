package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/testutil"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// TestPhasesFollowModelAndTool は、処理段階が準備中→モデル通信中→ツール実行中の順で通知されることを固定する。
func TestPhasesFollowModelAndTool(t *testing.T) {
	f := newFixture(t)
	f.toolStep("これから実行します", toolCall("call_1", "echo hello"))
	f.textStep("完了しました")

	a := f.newAgent()
	_ = f.runTurn(t.Context(), a, "テストを実行して")

	phases := f.events.Phases()
	wantPrefix := []string{agent.PhasePreparing, agent.PhasePreparing, agent.PhaseModel, agent.PhaseTool}
	if len(phases) < len(wantPrefix) {
		t.Fatalf("phases = %v, want %v…", phases, wantPrefix)
	}
	for i, want := range wantPrefix {
		if phases[i] != want {
			t.Errorf("phases[%d] = %q, want %q（全体: %v）", i, phases[i], want, phases)
		}
	}
	// ツール完了後は次反復の準備中を挟んで再びモデル通信中になる。
	foundModelAfterTool := false
	for i, phase := range phases {
		if phase == agent.PhaseTool {
			for _, after := range phases[i+1:] {
				if after == agent.PhaseModel {
					foundModelAfterTool = true
				}
			}
		}
	}
	if !foundModelAfterTool {
		t.Errorf("ツール後にモデル通信中へ戻っていません: %v", phases)
	}
}

// TestRunTurnExecutesBashAndReplies は「bash 実行 → 結果を読む → 最終応答」を確認する。
func TestRunTurnExecutesBashAndReplies(t *testing.T) {
	f := newFixture(t)
	f.toolStep("これから実行します", toolCall("call_1", "echo hello"))
	f.textStep("完了しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "テストを実行して")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	if outcome.Text != "完了しました" {
		t.Errorf("Text = %q", outcome.Text)
	}
	if outcome.Seq != 1 {
		t.Errorf("Seq = %d, want 1", outcome.Seq)
	}

	messages := readMessages(t, f.session)
	if !strings.HasPrefix(messages[0].Content.Text(), "<context>") {
		t.Error("初回ユーザーメッセージに <context> がありません")
	}
	if len(messages) < 4 {
		t.Fatalf("メッセージ数 = %d, want 4 以上: %+v", len(messages), messages)
	}
	if messages[len(messages)-1].Role != transcript.RoleAssistant ||
		messages[len(messages)-1].Content.Text() != "完了しました" {
		t.Errorf("末尾が最終応答ではありません: %+v", messages[len(messages)-1])
	}

	toolResults := toolMessagesOf(messages)
	if len(toolResults) != 1 {
		t.Fatalf("ツール結果数 = %d, want 1", len(toolResults))
	}
	if !strings.Contains(toolResults[0].Content.Text(), "hello") ||
		!strings.Contains(toolResults[0].Content.Text(), "exit code: 0") {
		t.Errorf("ツール結果 = %q", toolResults[0].Content.Text())
	}
	if toolResults[0].ToolCallID != "call_1" {
		t.Errorf("tool_call_id = %q", toolResults[0].ToolCallID)
	}

	turn := f.turn(t, outcome.TurnID)
	if turn.Status != repository.TurnReplied {
		t.Errorf("DB のターン状態 = %s, want replied", turn.Status)
	}

	// イベント: 本文 delta・ツール開始/終了・ステータス行。
	if deltas := strings.Join(f.events.Deltas(), ""); deltas == "" {
		t.Error("本文 delta が通知されていません")
	}
	tools := f.events.Tools()
	if len(tools) != 2 || tools[0].Phase != agent.ToolStarted || tools[1].Phase != agent.ToolCompleted {
		t.Errorf("ツールイベント = %+v", tools)
	}
	if tools[1].Summary == "" || tools[1].Failed {
		t.Errorf("ツール終了イベント = %+v", tools[1])
	}
	if statuses := f.events.Statuses(); len(statuses) == 0 || !strings.HasPrefix(statuses[len(statuses)-1], "[turn 1]") {
		t.Errorf("ステータス通知 = %+v", statuses)
	}

	// トレース: モデル 2 回とツール 1 回。
	trace := readTrace(t, f.session)
	modelLines, toolLines := 0, 0
	for _, line := range trace {
		switch line["type"] {
		case "model":
			modelLines++
		case "tool":
			toolLines++
		}
	}
	if modelLines != 2 || toolLines != 1 {
		t.Errorf("トレース = model %d 行, tool %d 行, want 2 / 1", modelLines, toolLines)
	}

	// リクエスト: system プロンプト・既定ツール 5 つ・会話の追記。
	requests := f.chat.Requests()
	if len(requests) != 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2", len(requests))
	}
	// transcript のパスは system プロンプト本文には載せず、初回の <context> が持つ。
	if strings.Contains(requests[0].System, f.session.TranscriptPath()) {
		t.Errorf("system プロンプト本文に transcript のパスが漏れています: %s", requests[0].System)
	}
	var ctxText string
	for _, m := range requests[0].Messages {
		if strings.Contains(m.Content.Text(), "<context>") {
			ctxText = m.Content.Text()
			break
		}
	}
	if !strings.Contains(ctxText, f.session.TranscriptPath()) {
		t.Errorf("<context> に transcript のパスがありません: %s", ctxText)
	}
	if names := toolNames(requests[0].Tools); !slices.Equal(names, []string{"bash", "edit", "write", "tool_search", "tool_invoke"}) {
		t.Errorf("既定のツール定義 = %v, want [bash edit write tool_search tool_invoke]", names)
	}
	if len(requests[1].Messages) <= len(requests[0].Messages) {
		t.Error("2 回目のリクエストにツール結果が含まれていません")
	}
}

// TestRunTurnRunsTestReadFixRerunLoop は完了条件（テスト実行 → 結果読取 → 修正 → 再実行）を確認する。
func TestRunTurnRunsTestReadFixRerunLoop(t *testing.T) {
	f := newFixture(t)
	statusPath := filepath.Join(f.cwd, "status.txt")
	if err := os.WriteFile(statusPath, []byte("fail\n"), 0o600); err != nil {
		t.Fatalf("状態ファイルを作成できませんでした: %v", err)
	}

	checkCommand := testutil.ToolHelperCommand("check", statusPath)
	f.toolStep("", toolCall("call_1", checkCommand))
	f.toolStep("", toolCall("call_2", testutil.ToolHelperCommand("cat-status", statusPath)))
	f.toolStep("", toolCall("call_3", testutil.ToolHelperCommand("write-pass", statusPath)))
	f.toolStep("", toolCall("call_4", checkCommand))
	f.textStep("テストが通りました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "テストを直して")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	if len(f.chat.Requests()) != 5 {
		t.Errorf("モデル呼び出し回数 = %d, want 5", len(f.chat.Requests()))
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 4 {
		t.Fatalf("ツール結果数 = %d, want 4", len(results))
	}
	if !strings.Contains(results[0].Content.Text(), "exit code: 1") {
		t.Errorf("1 回目の結果 = %q, want 失敗", results[0].Content.Text())
	}
	if !strings.Contains(results[1].Content.Text(), "fail") {
		t.Errorf("2 回目の結果 = %q, want fail", results[1].Content.Text())
	}
	if !strings.Contains(results[3].Content.Text(), "pass") ||
		!strings.Contains(results[3].Content.Text(), "exit code: 0") {
		t.Errorf("4 回目の結果 = %q, want pass と exit 0", results[3].Content.Text())
	}
}

// TestRunTurnStopsAtMaxCost は R-AGT-2 のコスト上限を確認する。
func TestRunTurnStopsAtMaxCost(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.MaxCostUSD = 0.5
	f.cfg.ModelOverrides = map[string]config.ModelOverride{
		"kimi-k3": {Pricing: config.Pricing{Input: 1, Output: 1}},
	}
	f.chat.push(step{
		text:      "",
		toolCalls: []transcript.ToolCall{toolCall("call_1", "echo hello")},
		usage:     &provider.Usage{PromptTokens: 1_000_000, CompletionTokens: 0, TotalTokens: 1_000_000},
	})

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "コスト上限の確認")

	if outcome.Status != repository.TurnStoppedMaxCost {
		t.Fatalf("Status = %s, want stopped_max_cost（Error: %s）", outcome.Status, outcome.Error)
	}
	if outcome.Usage.CostUSD == nil || *outcome.Usage.CostUSD != 1 {
		t.Errorf("Usage.CostUSD = %v, want 1", outcome.Usage.CostUSD)
	}
	if results := toolMessagesOf(readMessages(t, f.session)); len(results) != 0 {
		t.Errorf("コスト上限後にツールが実行されています: %d 件", len(results))
	}
	if turn := f.turn(t, outcome.TurnID); turn.Status != repository.TurnStoppedMaxCost {
		t.Errorf("DB のターン状態 = %s", turn.Status)
	}
}

// TestRunTurnFailsAfterEmptyResponses は R-AGT-6 を確認する。
func TestRunTurnFailsAfterEmptyResponses(t *testing.T) {
	f := newFixture(t)
	for range 3 {
		f.textStep("   ")
	}

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "空応答の確認")

	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "3 回連続") {
		t.Errorf("Error = %q", outcome.Error)
	}
	if calls := len(f.chat.Requests()); calls != 3 {
		t.Errorf("モデル呼び出し回数 = %d, want 3", calls)
	}
	if turn := f.turn(t, outcome.TurnID); turn.Status != repository.TurnError {
		t.Errorf("DB のターン状態 = %s", turn.Status)
	}
}

// TestRunTurnInterruptCompletesToolCalls は A9 の契約を確認する。
func TestRunTurnInterruptCompletesToolCalls(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", toolCall("call_1", testutil.ToolHelperCommand("sleep")), toolCall("call_2", "echo second"))

	a := f.newAgent()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	outcome := f.runTurn(ctx, a, "停止の確認")

	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "利用者が停止しました") {
		t.Errorf("Error = %q", outcome.Error)
	}
	messages := readMessages(t, f.session)
	results := toolMessagesOf(messages)
	if len(results) != 2 {
		t.Fatalf("ツール結果数 = %d, want 2（未完了分の補完）: %+v", len(results), messages)
	}
	for _, result := range results {
		if result.Content.Text() != session.InterruptedToolResult {
			t.Errorf("ツール結果 = %q, want %q", result.Content.Text(), session.InterruptedToolResult)
		}
	}
	if turn := f.turn(t, outcome.TurnID); turn.Status != repository.TurnError {
		t.Errorf("DB のターン状態 = %s, want error", turn.Status)
	}
	// transcript は常に有効な JSON（readMessages が検証済み）で、中断ノートが残る。
	found := false
	for _, message := range messages {
		if strings.HasPrefix(message.Content.Text(), "[harness] ") {
			found = true
		}
	}
	if !found {
		t.Error("中断の [harness] ノートがありません")
	}
	// 中断ノートはツール結果の後ろに置く。間に挟まると Responses が 400 になる。
	lastTool := -1
	note := -1
	for index, message := range messages {
		if message.Role == transcript.RoleTool {
			lastTool = index
		}
		if strings.Contains(message.Content.Text(), "中断しました") {
			note = index
		}
	}
	if note < 0 || lastTool < 0 {
		t.Fatalf("中断ノートかツール結果がありません: %+v", messages)
	}
	if note < lastTool {
		t.Errorf("中断ノート（%d 番目）がツール結果（%d 番目）より前にあります", note, lastTool)
	}
}

// TestRunTurnAdoptsExternalEditDuringToolExecution は A10 / A26 の契約を確認する。
func TestRunTurnAdoptsExternalEditDuringToolExecution(t *testing.T) {
	f := newFixture(t)

	// ツール実行中にモデルが transcript を編集した状況を作る。
	// ツール呼び出しの宣言は残すため、追記されるツール結果は有効なまま残る。
	edited := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("<context></context>\n\nタスク")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("モデルが書いた要約")},
		{
			Role:      transcript.RoleAssistant,
			Content:   transcript.TextContent(""),
			ToolCalls: []transcript.ToolCall{toolCall("call_1", "echo nothing")},
		},
	}
	data, err := transcript.Marshal(edited)
	if err != nil {
		t.Fatalf("編集内容の変換に失敗しました: %v", err)
	}
	editedPath := filepath.Join(t.TempDir(), "edited.json")
	if err := os.WriteFile(editedPath, data, 0o600); err != nil {
		t.Fatalf("編集内容の書き出しに失敗しました: %v", err)
	}
	command := testutil.ToolHelperCommand("copy-transcript", editedPath, f.session.TranscriptPath())
	f.toolStep("", toolCall("call_1", command))
	f.textStep("編集を反映しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "タスク")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	messages := readMessages(t, f.session)
	if messages[1].Content.Text() != "モデルが書いた要約" {
		t.Fatalf("編集内容が採用されていません: %+v", messages)
	}
	results := toolMessagesOf(messages)
	if len(results) != 1 || results[0].ToolCallID != "call_1" {
		t.Fatalf("未保存の末尾項目（ツール結果）が失われています: %+v", messages)
	}
	if !strings.Contains(results[0].Content.Text(), "exit code: 0") {
		t.Errorf("ツール結果 = %q", results[0].Content.Text())
	}
	if last := messages[len(messages)-1]; last.Content.Text() != "編集を反映しました" {
		t.Errorf("最終応答 = %+v", last)
	}

	// DB 投影も編集版と追記の両方に合わせて作り直される（A19 / A26）。
	rows, err := f.repos.Messages.ListBySession(t.Context(), f.session.ID())
	if err != nil {
		t.Fatalf("messages の読み込みに失敗しました: %v", err)
	}
	if len(rows) != len(messages) {
		t.Errorf("DB 投影の件数 = %d, want %d", len(rows), len(messages))
	}
	if rows[1].Content != "モデルが書いた要約" {
		t.Errorf("DB 投影に編集内容がありません: %+v", rows[1])
	}
}

// TestNotesDoNotBecomeTurnBoundariesAfterRebuild は A34 の契約を確認する。
func TestNotesDoNotBecomeTurnBoundariesAfterRebuild(t *testing.T) {
	f := newFixture(t)
	f.textStep("1 回目")
	f.textStep("2 回目")
	f.textStep("3 回目")
	a := f.newAgent()
	ctx := t.Context()
	f.runTurn(ctx, a, "最初のタスク")
	f.runTurn(ctx, a, "2 つ目のタスク")

	turns, err := f.repos.Turns.ListBySession(ctx, f.session.ID())
	if err != nil {
		t.Fatalf("ターンの読み込みに失敗しました: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("ターン数 = %d, want 2", len(turns))
	}

	// ステータス行・ハーネスノートを含む transcript を外部編集し、DB を再構築する。
	messages := readMessages(t, f.session)
	messages = append(messages,
		transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent("[turn 99] context 1 tokens")},
		transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 外部から足したノート")},
	)
	writeTranscript(t, f.session, messages)
	if _, err := f.session.Sync(ctx); err != nil {
		t.Fatalf("再同期に失敗しました: %v", err)
	}

	turns, err = f.repos.Turns.ListBySession(ctx, f.session.ID())
	if err != nil {
		t.Fatalf("ターンの読み込みに失敗しました: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("再構築後のターン数 = %d, want 2（ノートは境界にしない）", len(turns))
	}
	if !strings.HasSuffix(turns[0].UserText, "最初のタスク") || turns[1].UserText != "2 つ目のタスク" {
		t.Errorf("ターンの user_text = %q / %q", turns[0].UserText, turns[1].UserText)
	}

	// 次のターンは 3 番目として続く。
	outcome := f.runTurn(ctx, a, "3 つ目のタスク")
	if outcome.Seq != 3 {
		t.Errorf("次のターンの Seq = %d, want 3", outcome.Seq)
	}
}

// TestRunTurnRebasesOnSnapshot は R-PRV-3 の表示再基準化を確認する。
func TestRunTurnRebasesOnSnapshot(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{snapshot: true, deltas: []string{"捨てる本文"}, text: "新しい本文"})

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "再基準化の確認")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied", outcome.Status)
	}
	if outcome.Text != "新しい本文" {
		t.Errorf("Text = %q, want 新しい本文（古い delta を混ぜない）", outcome.Text)
	}
	if snapshots := f.events.Snapshots(); len(snapshots) != 1 || snapshots[0] != "" {
		t.Errorf("snapshot 通知 = %+v, want 1 件の空 snapshot", snapshots)
	}
	messages := readMessages(t, f.session)
	if got := messages[len(messages)-1].Content.Text(); got != "新しい本文" {
		t.Errorf("アシスタント本文 = %q", got)
	}
}

// TestRunTurnReturnsToolArgumentErrorsToModel は R-TOL-11 のループ内動作を確認する。
func TestRunTurnReturnsToolArgumentErrorsToModel(t *testing.T) {
	f := newFixture(t)
	f.toolStep("", transcript.ToolCall{
		ID:   "call_1",
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "bash",
			Arguments: `{"command":"echo hi","description":"d","bogus":1}`,
		},
	})
	f.textStep("引数を直しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "引数検証の確認")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied", outcome.Status)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 || !strings.HasPrefix(results[0].Content.Text(), "ERROR: ") ||
		!strings.Contains(results[0].Content.Text(), "unknown field") {
		t.Errorf("ツール結果 = %+v", results)
	}
}

// TestRunTurnConsumesCallBudgetPerTurn は、ターン単位の MCP 呼び出し予算が作られ、
// 上限に達した後もターンが ERROR: の結果で続くことを確認する（R-MCP-17 / B7）。
//
// 予算は 1 ターンに 1 つ作り、次のターンでは新しく作り直す。
func TestRunTurnConsumesCallBudgetPerTurn(t *testing.T) {
	f := newFixture(t)
	probe := &budgetProbe{}
	a := f.newBudgetAgent(2, probe)

	for i := range 3 {
		f.toolStep("", probeCall("call_"+strconv.Itoa(i+1)))
	}
	f.textStep("予算の確認が終わりました")
	outcome := f.runTurn(t.Context(), a, "予算の確認")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	if got := probe.count(); got != 2 {
		t.Errorf("実行した呼び出し = %d, want 2（上限で止まる）", got)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 3 {
		t.Fatalf("ツール結果数 = %d, want 3", len(results))
	}
	if got := results[2].Content.Text(); got != "ERROR: mcp call budget exceeded (limit 2)" {
		t.Errorf("3 回目の結果 = %q, want 予算超過の ERROR:", got)
	}

	// 次のターンは新しい予算で始まる。
	f.toolStep("", probeCall("call_4"))
	f.textStep("次のターン")
	if outcome := f.runTurn(t.Context(), a, "次のターン"); outcome.Status != repository.TurnReplied {
		t.Fatalf("2 ターンの Status = %s, want replied", outcome.Status)
	}
	if got := probe.count(); got != 3 {
		t.Errorf("合計の実行回数 = %d, want 3（ターンごとにリセット）", got)
	}
}

// TestRunTurnKeepsCallBudgetAcrossInjectedIterations は、差し込みを含むターン内の
// 反復間で予算が共有されることを確認する（R-MCP-17）。
//
// 差し込みは同じ loop 呼び出しの中で消費されるため、このテストは loop 再入
// （RunExistingTurn の for）そのものは通らない。再入してもリセットされないことは、
// 予算を loop の中ではなく loopState に置く構造で担保する（agent.go の RunExistingTurn）。
func TestRunTurnKeepsCallBudgetAcrossInjectedIterations(t *testing.T) {
	f := newFixture(t)
	probe := &budgetProbe{}
	a := f.newBudgetAgent(1, probe)

	f.toolStep("", probeCall("call_1"))
	f.toolStep("", probeCall("call_2"))
	f.textStep("差し込みを反映しました")
	f.chat.pushBeforeFirst(func(provider.Request) {
		if err := f.session.Inject(transcript.TextContent("追加の指示です")); err != nil {
			t.Errorf("差し込みに失敗しました: %v", err)
		}
	})
	outcome := f.runTurn(t.Context(), a, "差し込みと予算")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	if got := probe.count(); got != 1 {
		t.Errorf("実行した呼び出し = %d, want 1（差し込みでリセットしない）", got)
	}
	messages := readMessages(t, f.session)
	results := toolMessagesOf(messages)
	if len(results) != 2 {
		t.Fatalf("ツール結果数 = %d, want 2", len(results))
	}
	if got := results[1].Content.Text(); got != "ERROR: mcp call budget exceeded (limit 1)" {
		t.Errorf("差し込み後の結果 = %q, want 予算超過の ERROR:", got)
	}
	if !slices.ContainsFunc(messages, func(message transcript.Message) bool {
		return strings.Contains(message.Content.Text(), "追加の指示です")
	}) {
		t.Error("差し込みメッセージが transcript にありません")
	}
}

// TestCallBudgetTake は予算の消費と上限の意味を固定する（R-MCP-17）。
func TestCallBudgetTake(t *testing.T) {
	budget := tool.NewCallBudget(2)
	if used, ok := budget.Take(); !ok || used != 1 {
		t.Fatalf("1 回目 = (%d, %v), want (1, true)", used, ok)
	}
	if used, ok := budget.Take(); !ok || used != 2 {
		t.Fatalf("2 回目 = (%d, %v), want (2, true)", used, ok)
	}
	if used, ok := budget.Take(); ok || used != 2 {
		t.Fatalf("3 回目 = (%d, %v), want (2, false)（回数は増えない）", used, ok)
	}
	if used, ok := budget.Take(); ok || used != 2 {
		t.Fatalf("4 回目 = (%d, %v), want (2, false)", used, ok)
	}
	if got := budget.Limit(); got != 2 {
		t.Errorf("Limit = %d, want 2", got)
	}

	// 0 以下は無制限。nil も無制限。
	unlimited := tool.NewCallBudget(0)
	for i := 1; i <= 3; i++ {
		if used, ok := unlimited.Take(); !ok || used != i {
			t.Fatalf("無制限の %d 回目 = (%d, %v), want (%d, true)", i, used, ok, i)
		}
	}
	var none *tool.CallBudget
	if used, ok := none.Take(); !ok || used != 0 {
		t.Errorf("nil の Take = (%d, %v), want (0, true)", used, ok)
	}
	if got := none.Limit(); got != 0 {
		t.Errorf("nil の Limit = %d, want 0", got)
	}
}

// budgetProbe は ExecContext.Budget を消費するテスト用ツール。
//
// MCP アダプタと同じく、引数検証の後に相当する位置で予算を取り、取れないときは
// ERROR: の結果にしてターンを続ける（R-MCP-17）。実際に実行した回数を数える。
type budgetProbe struct {
	mu       sync.Mutex
	executed int
}

// Definition はツール定義を返す。
func (p *budgetProbe) Definition() tool.Definition {
	return tool.Definition{
		Name:       "budget_probe",
		Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

// Execute は予算を 1 回分消費して実行する。
func (p *budgetProbe) Execute(_ context.Context, _ json.RawMessage, exec tool.ExecContext) (tool.Outcome, error) {
	used, ok := exec.Budget.Take()
	if !ok {
		return tool.Outcome{
			Text:   fmt.Sprintf("ERROR: mcp call budget exceeded (limit %d)", exec.Budget.Limit()),
			Failed: true,
		}, nil
	}
	p.mu.Lock()
	p.executed++
	p.mu.Unlock()
	return tool.Outcome{Text: fmt.Sprintf("call %d", used)}, nil
}

// count は実際に実行した回数を返す。
func (p *budgetProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.executed
}

// newBudgetAgent は MCP 呼び出しの予算を設定した Agent を作る。
func (f *fixture) newBudgetAgent(limit int, extra ...tool.Tool) *agent.Agent {
	f.t.Helper()
	created, err := agent.New(agent.Options{
		Session:            f.session,
		Chat:               f.chat,
		Config:             f.cfg,
		Models:             provider.NewModelsStore(f.home),
		Events:             f.events.events(),
		ExtraTools:         extra,
		MCPMaxCallsPerTurn: limit,
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		f.t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return created
}

// probeCall は budgetProbe のツール呼び出しを作る。
func probeCall(id string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "budget_probe",
			Arguments: `{}`,
		},
	}
}

// TestRunTurnTruncatesLongOutput は A4 / R-TOL-10 をエージェント経由で確認する。
func TestRunTurnTruncatesLongOutput(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.ToolOutputMaxChars = 400
	f.toolStep("", toolCall("call_1", testutil.ToolHelperCommand("seq", "3000")))
	f.textStep("長い出力を確認しました")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "大量出力")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied", outcome.Status)
	}
	results := toolMessagesOf(readMessages(t, f.session))
	if len(results) != 1 {
		t.Fatalf("ツール結果数 = %d", len(results))
	}
	text := results[0].Content.Text()
	if len([]rune(text)) > 400 {
		t.Errorf("返却文字数 = %d, want <= 400", len([]rune(text)))
	}
	if !strings.Contains(text, "truncated; full output: ") {
		t.Errorf("全文パスの表示がありません: %s", text)
	}
	outputs, err := os.ReadDir(filepath.Join(f.session.Dir(), "outputs"))
	if err != nil || len(outputs) != 1 {
		t.Fatalf("outputs の保存 = %v（%d 件）", err, len(outputs))
	}
	if !strings.Contains(text, filepath.Join(f.session.Dir(), "outputs", outputs[0].Name())) {
		t.Errorf("結果に全文パスがありません: %s", text)
	}
}

// TestRunTurnDiscardsUnconsumedInjectionAfterProviderError は失敗後に未消費差込を次ターンへ持ち越さない。
func TestRunTurnDiscardsUnconsumedInjectionAfterProviderError(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{startErr: errors.New("provider failed")})
	f.chat.push(step{text: "次ターンの応答"})
	a := f.newAgent()
	f.chat.pushBeforeFirst(func(provider.Request) {
		if err := f.session.Inject(transcript.TextContent("前ターンの差込")); err != nil {
			t.Errorf("Inject: %v", err)
		}
	})
	first := f.runTurn(t.Context(), a, "最初")
	if first.Status != repository.TurnError {
		t.Fatalf("1ターン目 status = %s, want error", first.Status)
	}
	if f.session.HasInjected() {
		t.Fatal("失敗したターンの差込が未消費のまま残っています")
	}
	second := f.runTurn(t.Context(), a, "次")
	if second.Status != repository.TurnReplied {
		t.Fatalf("2ターン目 status = %s, want replied", second.Status)
	}
	for _, message := range f.chat.Requests()[1].Messages {
		if strings.Contains(message.Content.Text(), "前ターンの差込") {
			t.Fatal("前ターンの差込が次ターンの入力へ漏れています")
		}
	}
}

// TestRunTurnReportsProviderError はプロバイダ失敗がターンの error になることを確認する（R-AGT-8）。
func TestRunTurnReportsProviderError(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{startErr: errors.New("プロバイダに接続できません")})

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "失敗の確認")

	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "プロバイダに接続できません") {
		t.Errorf("Error = %q", outcome.Error)
	}
	if messages := readMessages(t, f.session); len(messages) == 0 {
		t.Error("transcript が空です")
	}
	if turn := f.turn(t, outcome.TurnID); turn.Status != repository.TurnError {
		t.Errorf("DB のターン状態 = %s", turn.Status)
	}
}

// TestAgentContextBlockOnlyOnFirstTurn は A33 と R-PRM-3 を確認する。
func TestAgentContextBlockOnlyOnFirstTurn(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(filepath.Join(f.home, "AGENTS.md"), []byte("ユーザー指示です\n"), 0o600); err != nil {
		t.Fatalf("ユーザー AGENTS.md を作成できませんでした: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.cwd, "AGENTS.md"), []byte("プロジェクト指示です\n"), 0o600); err != nil {
		t.Fatalf("プロジェクト AGENTS.md を作成できませんでした: %v", err)
	}

	otherCWD := t.TempDir()
	other, err := f.manager.Create(t.Context(), session.CreateInput{
		CWD: otherCWD, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("2 つ目のセッション作成に失敗しました: %v", err)
	}
	otherAgent, err := agent.New(agent.Options{Session: other, Chat: f.chat, Config: f.cfg})
	if err != nil {
		t.Fatalf("2 つ目の Agent 作成に失敗しました: %v", err)
	}
	a := f.newAgent()

	// system プロンプト本文はパスを持たないため、セッション間で混同しないことだけを見る。
	// 自セッションのパスは各エージェントの <context> 側にある（下の 2 ターン検証で確認）。
	if strings.Contains(otherAgent.SystemPrompt(), other.TranscriptPath()) ||
		strings.Contains(otherAgent.SystemPrompt(), f.session.TranscriptPath()) {
		t.Errorf("2 つ目のセッションの system プロンプトにパスが漏れています: %s", otherAgent.SystemPrompt())
	}
	if strings.Contains(a.SystemPrompt(), f.session.TranscriptPath()) {
		t.Error("system プロンプト本文に自セッションの transcript パスが漏れています")
	}

	f.textStep("1 ターン目")
	f.textStep("2 ターン目")
	f.runTurn(t.Context(), a, "最初のタスク")
	f.runTurn(t.Context(), a, "次のタスク")

	requests := f.chat.Requests()
	if len(requests) != 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2", len(requests))
	}
	first := contextMessages(requests[0].Messages)
	if len(first) != 1 {
		t.Fatalf("初回リクエストの <context> 数 = %d, want 1", len(first))
	}
	for _, want := range []string{"プロジェクト指示です", f.cwd, f.session.ID()} {
		if !strings.Contains(first[0], want) {
			t.Errorf("初回 <context> に %q がありません: %s", want, first[0])
		}
	}
	// ユーザー AGENTS.md（$FREEMAN_HOME/AGENTS.md）は読まない。
	if strings.Contains(first[0], "ユーザー指示です") {
		t.Error("初回 <context> にユーザー AGENTS.md が入っています")
	}
	if second := contextMessages(requests[1].Messages); len(second) != 1 {
		t.Errorf("2 ターン目の <context> 数 = %d, want 1（再送しない）", len(second))
	}
}

// TestAgentIncludesSystemPromptAppend は R-PRM-6 を確認する。
func TestAgentIncludesSystemPromptAppend(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.SystemPromptAppend = "回答は日本語で行う。"
	a := f.newAgent()
	if got := a.SystemPrompt(); !strings.HasSuffix(got, "回答は日本語で行う。\n") {
		t.Errorf("システムプロンプト末尾に追記がありません: %s", got)
	}
}

// TestRunTurnAppendsStatusLineAndProgressNote は R-STS-1 / R-PRM-4 を確認する。
func TestRunTurnAppendsStatusLineAndProgressNote(t *testing.T) {
	f := newFixture(t)
	f.textStep("done")
	a := f.newAgent()
	f.runTurn(t.Context(), a, "ステータス行の確認")

	messages := readMessages(t, f.session)
	notes := 0
	for _, message := range messages {
		text := message.Content.Text()
		if strings.HasPrefix(text, "[turn 1] ") {
			notes++
			for _, want := range []string{"context ", "total in ", "out "} {
				if !strings.Contains(text, want) {
					t.Errorf("ステータス行に %q がありません: %s", want, text)
				}
			}
			if strings.Contains(text, "context 0 tokens") {
				continue
			}
		}
		if strings.HasPrefix(text, "[harness] ") && text == "[harness] Before a long step, write one short line of progress in the user's language." {
			notes++
		}
	}
	if notes < 2 {
		t.Errorf("ステータス行と進捗ノートの追記 = %d 件, want 2 件以上: %+v", notes, messages)
	}

	// progress_updates=false では進捗ノートを追記しない。
	quiet := newFixture(t)
	quiet.cfg.Agent.ProgressUpdates = false
	quiet.textStep("done")
	quietAgent := quiet.newAgent()
	quiet.runTurn(t.Context(), quietAgent, "進捗なしの確認")
	for _, message := range readMessages(t, quiet.session) {
		if strings.Contains(message.Content.Text(), "Before a long step") {
			t.Errorf("progress_updates=false なのに進捗ノートがあります: %+v", message)
		}
	}
}

// TestTraceExcludesImageDataURL は R-TRC-2 を確認する。
func TestTraceExcludesImageDataURL(t *testing.T) {
	f := newFixture(t)
	dataURL := "data:image/png;base64,QUEgU0VDUkVU"
	f.toolStep("", transcript.ToolCall{
		ID:   "call_1",
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "bash",
			Arguments: `{"command":"echo hi","description":"` + dataURL + `"}`,
		},
	})
	f.textStep("done")

	a := f.newAgent()
	f.runTurn(t.Context(), a, "トレースの確認")

	raw, err := os.ReadFile(filepath.Join(f.session.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("trace.jsonl を読めませんでした: %v", err)
	}
	if strings.Contains(string(raw), "QUEgU0VDUkVU") {
		t.Errorf("トレースに画像 data URL が残っています: %s", raw)
	}
	if !strings.Contains(string(raw), "[image data URL removed]") {
		t.Errorf("data URL の除去表記がありません: %s", raw)
	}
}

// toolMessagesOf はツール結果メッセージだけを返す。
func toolMessagesOf(messages []transcript.Message) []transcript.Message {
	results := make([]transcript.Message, 0, len(messages))
	for _, message := range messages {
		if message.Role == transcript.RoleTool {
			results = append(results, message)
		}
	}
	return results
}

// contextMessages は <context> を含むメッセージ本文を返す。
func contextMessages(messages []transcript.Message) []string {
	found := make([]string, 0, 1)
	for _, message := range messages {
		if text := message.Content.Text(); strings.Contains(text, "<context>") {
			found = append(found, text)
		}
	}
	return found
}

// toolNames は送信したツール定義の名前を順に返す。
func toolNames(tools []provider.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, item := range tools {
		names = append(names, item.Function.Name)
	}
	return names
}

// TestAssistantTextTrailingNewlinesTrimmed は、モデル本文の末尾改行が保存されないことを確認する。
func TestAssistantTextTrailingNewlinesTrimmed(t *testing.T) {
	f := newFixture(t)
	f.toolStep("これから実行します\n\n\n", toolCall("call_1", "echo hello"))
	f.textStep("完了しました\n\n")

	a := f.newAgent()
	outcome := f.runTurn(t.Context(), a, "テストを実行して")
	if strings.HasSuffix(outcome.Text, "\n") {
		t.Errorf("outcome.Text が改行で終わっています: %q", outcome.Text)
	}
	messages := readMessages(t, f.session)
	var assistantTexts []string
	for _, message := range messages {
		if message.Role == transcript.RoleAssistant {
			assistantTexts = append(assistantTexts, message.Content.Text())
		}
	}
	if len(assistantTexts) != 2 {
		t.Fatalf("assistant 応答 = %d 件, want 2: %+v", len(assistantTexts), messages)
	}
	if got := assistantTexts[0]; got != "これから実行します" {
		t.Errorf("ツール前置きの保存本文 = %q, want これから実行します", got)
	}
	if got := assistantTexts[1]; got != "完了しました" {
		t.Errorf("最終返答の保存本文 = %q, want 完了しました", got)
	}
}
