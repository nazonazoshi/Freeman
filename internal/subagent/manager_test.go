package subagent_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/testutil"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// TestChildInvalidToolArgumentsFinishAsFailed は不正なツール引数で子の Append が失敗した後、
// ターン確定が回復されて親画面（subagent_runs）と子画面（turns）が failed/error で一致することを確認する。
func TestChildInvalidToolArgumentsFinishAsFailed(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash", `{"command":`)}})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Label: "調査"}},
	})
	if len(result.Outcomes) != 1 {
		t.Fatalf("Outcomes = %d 件, want 1", len(result.Outcomes))
	}
	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusFailed || !outcome.Failed {
		t.Fatalf("Outcome = %+v, want failed", outcome)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Status != repository.RunFailed {
		t.Fatalf("subagent_runs = %+v, want failed が 1 件", runs)
	}

	turns, err := f.repos.Turns.ListBySession(t.Context(), outcome.ChildSessionID)
	if err != nil {
		t.Fatalf("子ターンの取得に失敗しました: %v", err)
	}
	if len(turns) != 1 {
		t.Fatalf("子ターン = %d 件, want 1", len(turns))
	}
	if turns[0].Status == repository.TurnRunning {
		t.Errorf("子ターンが running のまま残っています: %+v", turns[0])
	}
	if turns[0].Status != repository.TurnError || turns[0].EndedAt == nil {
		t.Errorf("子ターン = %+v, want error + ended_at", turns[0])
	}
	if turns[0].Error == nil ||
		!strings.Contains(*turns[0].Error, "function.arguments が JSON ではありません") ||
		strings.Contains(*turns[0].Error, "transcript を同期できませんでした") {
		t.Errorf("子ターンのエラー = %v, want 検証失敗の第1期回復（フォールバックではない）", turns[0].Error)
	}

	child, err := f.sessions.Open(t.Context(), outcome.ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	for _, message := range readTranscript(t, child) {
		for _, call := range message.ToolCalls {
			if call.ID == "c1" {
				t.Errorf("不正なツール呼び出しが transcript に残っています: %+v", call)
			}
		}
	}
}

// TestRunCreatesChildSession は子セッションの記録を確認する（A52）。
func TestRunCreatesChildSession(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "子の最終メッセージ"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Label: "調査"}},
	})
	if len(result.Outcomes) != 1 {
		t.Fatalf("Outcomes = %d 件, want 1", len(result.Outcomes))
	}
	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusCompleted || outcome.Failed {
		t.Fatalf("Outcome = %+v, want completed", outcome)
	}
	if outcome.Text != "子の最終メッセージ" {
		t.Fatalf("Outcome.Text = %q", outcome.Text)
	}
	if outcome.Calls != 1 {
		t.Fatalf("Outcome.Calls = %d, want 1", outcome.Calls)
	}
	if outcome.Label != "調査" {
		t.Fatalf("Outcome.Label = %q, want 調査", outcome.Label)
	}

	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	child := children[0]
	if child.Kind != repository.KindSubagent {
		t.Fatalf("kind = %q, want %q", child.Kind, repository.KindSubagent)
	}
	if child.ParentID == nil || *child.ParentID != f.parent.ID() {
		t.Fatalf("parent_id = %v, want %s", child.ParentID, f.parent.ID())
	}
	if child.ParentTurnID == nil || *child.ParentTurnID != f.turnID {
		t.Fatalf("parent_turn_id = %v, want %s", child.ParentTurnID, f.turnID)
	}
	if child.Title == nil || *child.Title != "subagent: 調査" {
		t.Fatalf("title = %v, want subagent: 調査", child.Title)
	}
	if child.Provider != "opencode-go" || child.Model != "parent-model" {
		t.Fatalf("provider/model = %s/%s, want opencode-go/parent-model", child.Provider, child.Model)
	}
	if outcome.ChildSessionID != child.ID {
		t.Fatalf("Outcome.ChildSessionID = %q, want %q", outcome.ChildSessionID, child.ID)
	}

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}
	run := runs[0]
	if run.Status != repository.RunCompleted {
		t.Fatalf("run.Status = %q, want completed", run.Status)
	}
	if run.Label == nil || *run.Label != "調査" {
		t.Fatalf("run.Label = %v, want 調査", run.Label)
	}
	if run.Task != "調査してください" {
		t.Fatalf("run.Task = %q", run.Task)
	}
	if run.ChildSessionID != child.ID {
		t.Fatalf("run.ChildSessionID = %q, want %q", run.ChildSessionID, child.ID)
	}
	if run.Calls != 1 {
		t.Fatalf("run.Calls = %d, want 1", run.Calls)
	}
}

// TestParentTranscriptGetsOnlyFinalOutput は親に最終メッセージだけが返ることを確認する（A53）。
func TestParentTranscriptGetsOnlyFinalOutput(t *testing.T) {
	f := newFixture(t)
	subagentTool := f.newTool()
	parent := f.newParentAgent([]tool.Tool{subagentTool})

	// 親: subagent を呼ぶ → 子: bash を 1 回 → 子: 最終メッセージ → 親: 最終応答。
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("p1", "tool_invoke",
			`{"name":"subagent","arguments":{"task":"echo して報告してください","label":"調査","preset":"`+defaultPresetHash()+`"}}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash",
			`{"command":"echo CHILD-ONLY-OUTPUT","description":"子のツール出力"}`)}},
		step{text: "子の最終メッセージ"},
		step{text: "親の最終応答"},
	)
	if _, err := parent.RunTurn(t.Context(), transcript.TextContent("調べてください")); err != nil {
		t.Fatalf("親ターンの実行に失敗しました: %v", err)
	}
	f.chat.requireDrained(t)

	messages := readTranscript(t, f.parent)
	var toolText string
	for _, message := range messages {
		if message.Role == transcript.RoleTool {
			toolText = message.Content.Text()
		}
	}
	if toolText == "" {
		t.Fatalf("親の transcript にツール結果がありません: %+v", messages)
	}
	if !strings.Contains(toolText, "子の最終メッセージ") {
		t.Fatalf("親のツール結果に子の最終メッセージがありません: %q", toolText)
	}
	if strings.Contains(toolText, "CHILD-ONLY-OUTPUT") {
		t.Fatalf("子のツール出力が親の transcript に混ざっています: %q", toolText)
	}

	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	child, err := f.sessions.Open(t.Context(), children[0].ID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	var childToolText string
	for _, message := range readTranscript(t, child) {
		if message.Role == transcript.RoleTool {
			childToolText = message.Content.Text()
		}
	}
	if !strings.Contains(childToolText, "CHILD-ONLY-OUTPUT") {
		t.Fatalf("子のツール結果が子の transcript にありません: %q", childToolText)
	}
}

// TestChildHasFullToolsExceptSubagent は子の公開集合を確認する（A50 / A54）。
func TestChildHasFullToolsExceptSubagent(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "ok"})
	f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("子のモデル呼び出しがありません")
	}
	names := toolNames(requests[0].Tools)
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if !slices.Equal(names, want) {
		t.Fatalf("子の公開ツール = %v, want %v", names, want)
	}
	if slices.Contains(names, subagent.Name) {
		t.Fatalf("子に %s が公開されています: %v", subagent.Name, names)
	}
}

// TestChildInheritsAlwaysPublicTools は子の公開集合へ always_public を引き継ぐことを確認する（A54）。
func TestChildInheritsAlwaysPublicTools(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools.Search.AlwaysPublic = []string{"mcp__docs__alpha"}
	f.mcp.set(newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ok"))
	f.chat.push(step{text: "ok"})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("子のモデル呼び出しがありません")
	}
	names := toolNames(requests[0].Tools)
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke", "mcp__docs__alpha"}
	if !slices.Equal(names, want) {
		t.Fatalf("子の公開ツール = %v, want %v", names, want)
	}
	if slices.Contains(names, subagent.Name) {
		t.Fatalf("子に %s が公開されています: %v", subagent.Name, names)
	}

	// 子のスナップショットにも tools 節が引き継がれる（§4.4.1）。
	child, err := f.sessions.Open(t.Context(), result.Outcomes[0].ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	snapshot := child.Snapshot()
	if snapshot == nil {
		t.Fatal("子のスナップショットがありません")
	}
	if !slices.Equal(snapshot.Tools.Search.AlwaysPublic, f.cfg.Tools.Search.AlwaysPublic) {
		t.Fatalf("子のスナップショットの always_public = %v, want %v",
			snapshot.Tools.Search.AlwaysPublic, f.cfg.Tools.Search.AlwaysPublic)
	}
}

// TestRunCallWithoutMCPTools は MCPTools が nil でも子を実行できることを確認する（R-SUB-15a）。
func TestRunCallWithoutMCPTools(t *testing.T) {
	f := newFixture(t)
	f.manager = f.newManagerWithMCP(nil)
	f.chat.push(step{text: "MCP なしの応答"})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusCompleted || outcome.Text != "MCP なしの応答" {
		t.Fatalf("Outcome = %+v, want completed", outcome)
	}
	names := toolNames(f.chat.Requests()[0].Tools)
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke"}
	if !slices.Equal(names, want) {
		t.Fatalf("子の公開ツール = %v, want %v", names, want)
	}
}

// TestParentDoesNotPublishSubagent は親でも subagent が tools へ公開されないことを確認する（A50 / R-SUB-3）。
func TestParentDoesNotPublishSubagent(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools.Search.AlwaysPublic = []string{"mcp__docs__alpha"}
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ok")
	subagentTool := f.newTool()
	parent := f.newParentAgent([]tool.Tool{alpha, subagentTool})

	f.chat.push(step{text: "親の応答"})
	if _, err := parent.RunTurn(t.Context(), transcript.TextContent("こんにちは")); err != nil {
		t.Fatalf("親ターンの実行に失敗しました: %v", err)
	}
	f.chat.requireDrained(t)

	names := toolNames(f.chat.Requests()[0].Tools)
	want := []string{"bash", "edit", "write", "tool_search", "tool_invoke", "mcp__docs__alpha"}
	if !slices.Equal(names, want) {
		t.Fatalf("親の公開ツール = %v, want %v", names, want)
	}
}

// TestPresetSelectsModel はプリセットで provider / model が切り替わることを確認する（A70a / A70e）。
func TestPresetSelectsModel(t *testing.T) {
	f := newFixture(t)
	f.saveModels("openrouter", provider.Model{ID: "preset-model"})
	f.setPresets(config.SubagentPreset{
		Name:        "上位サブ",
		Provider:    "openrouter",
		Model:       "preset-model",
		Description: "高性能だが高コスト。難しい実装判断やレビュー用",
	})
	f.chat.push(step{text: "プリセットの応答"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "レビューしてください", Preset: presetHashForTest(config.SubagentPreset{Name: "上位サブ", Description: "高性能だが高コスト。難しい実装判断やレビュー用"})}},
	})
	outcome := result.Outcomes[0]
	if outcome.Preset != "上位サブ" {
		t.Fatalf("Outcome.Preset = %q, want 上位サブ", outcome.Preset)
	}

	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	child := children[0]
	if child.Provider != "openrouter" || child.Model != "preset-model" {
		t.Fatalf("provider/model = %s/%s, want openrouter/preset-model", child.Provider, child.Model)
	}
	if child.Preset == nil || *child.Preset != "上位サブ" {
		t.Fatalf("preset = %v, want 上位サブ", child.Preset)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Preset == nil || *runs[0].Preset != "上位サブ" {
		t.Fatalf("subagent_runs のプリセットが記録されていません: %+v", runs)
	}

	requests := f.chat.Requests()
	if requests[0].Model != "preset-model" {
		t.Fatalf("子のモデル = %q, want preset-model", requests[0].Model)
	}
	// 用途説明はツール説明にだけ載せ、子の system プロンプトへは渡さない（A70e）。
	if strings.Contains(requests[0].System, "高性能だが高コスト") {
		t.Fatal("プリセットの用途説明が子の system プロンプトに入っています")
	}
}

// TestPresetRequired は preset 未指定・model 直接指定を拒否し、
// ハッシュ指定では正規名で記録されることを確認する。
func TestPresetRequired(t *testing.T) {
	setup := func(t *testing.T) *fixture {
		t.Helper()
		f := newFixture(t)
		f.saveModels("opencode-go", provider.Model{ID: "parent-model"}, provider.Model{ID: "other-model"})
		f.setPresets(
			config.SubagentPreset{Name: "コディ", Provider: "opencode-go", Model: "parent-model", Description: "コーディング用途"},
			config.SubagentPreset{Name: "レブ", Provider: "opencode-go", Model: "other-model", Description: "レビュー用途"},
		)
		return f
	}

	// preset 未指定はエラーになり、子を作らない。
	t.Run("preset未指定を拒否", func(t *testing.T) {
		f := setup(t)
		_, err := f.manager.RunCall(t.Context(), f.parent, f.cfg, f.turnID, subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "検証"}},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "preset is required") {
			t.Fatalf("err = %v, want preset is required", err)
		}
		if children := f.childSessions(t); len(children) != 0 {
			t.Fatalf("子セッション = %d 件, want 0", len(children))
		}
	})

	// model 直接指定も preset 必須として拒否する。
	t.Run("model直接指定を拒否", func(t *testing.T) {
		f := setup(t)
		_, err := f.manager.RunCall(t.Context(), f.parent, f.cfg, f.turnID, subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "検証", Model: "other-model"}},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "preset is required") {
			t.Fatalf("err = %v, want preset is required", err)
		}
	})

	// 番号指定は受け付けない（番号は並び替えでずれ、別のプリセットを指すため）。
	t.Run("番号指定を拒否", func(t *testing.T) {
		f := setup(t)
		_, err := f.manager.RunCall(t.Context(), f.parent, f.cfg, f.turnID, subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "検証", Preset: "#1"}},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), `unknown preset "#1"`) {
			t.Fatalf("err = %v, want unknown preset", err)
		}
		if children := f.childSessions(t); len(children) != 0 {
			t.Fatalf("子セッション = %d 件, want 0", len(children))
		}
	})

	// 名前込みハッシュ指定は正規名（レブ）で記録される。
	t.Run("ハッシュ指定は正規名で記録", func(t *testing.T) {
		f := setup(t)
		f.chat.push(step{text: "ハッシュ指定の応答"})
		hash := presetHashForTest(config.SubagentPreset{Name: "レブ", Description: "レビュー用途"})
		result := f.runCall(t, subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "検証", Preset: hash}},
		})
		if result.Outcomes[0].Preset != "レブ" {
			t.Fatalf("Outcome.Preset = %q, want レブ", result.Outcomes[0].Preset)
		}
	})
}

// TestPresetReasoningEffort はプリセットの Thinking Level が子へ渡ることを確認する。
func TestPresetReasoningEffort(t *testing.T) {
	f := newFixture(t)
	f.saveModels("openrouter", provider.Model{ID: "preset-model"})
	f.setPresets(config.SubagentPreset{
		Name:            "深いサブ",
		Provider:        "openrouter",
		Model:           "preset-model",
		ReasoningEffort: "low",
		Description:     "深く考えさせる",
	})
	f.chat.push(step{text: "深い応答"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "レビューしてください", Preset: presetHashForTest(config.SubagentPreset{Name: "深いサブ", Description: "深く考えさせる"})}},
	})
	if result.Outcomes[0].Status != subagent.StatusCompleted {
		t.Fatalf("Outcome = %+v", result.Outcomes[0])
	}
	requests := f.chat.Requests()
	if len(requests) == 0 || requests[0].ReasoningEffort != "low" {
		t.Fatalf("子の Thinking Level = %+v, want low", requests)
	}
	// 子スナップショットへも保存される（子セッション画面の表示用）。
	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	child, err := f.sessions.Open(t.Context(), children[0].ID)
	if err != nil {
		t.Fatalf("子セッションを開けません: %v", err)
	}
	snap := child.Snapshot()
	if snap == nil {
		t.Fatal("子スナップショットがありません")
	}
	if snap.Agent.ReasoningEffort != "low" {
		t.Fatalf("子スナップショットの Thinking Level = %q, want low", snap.Agent.ReasoningEffort)
	}
}

func TestPresetReasoningEffortInherit(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.ReasoningEffort = "medium"
	f.saveModels("opencode-go", provider.Model{ID: "preset-model"})
	f.setPresets(config.SubagentPreset{
		Name:        "親引き継ぎサブ",
		Provider:    "opencode-go",
		Model:       "preset-model",
		Description: "親の思考量を使う",
	})
	f.chat.push(step{text: "通常の応答"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Preset: presetHashForTest(config.SubagentPreset{Name: "親引き継ぎサブ", Description: "親の思考量を使う"})}},
	})
	if result.Outcomes[0].Status != subagent.StatusCompleted {
		t.Fatalf("Outcome = %+v", result.Outcomes[0])
	}
	requests := f.chat.Requests()
	if len(requests) == 0 || requests[0].ReasoningEffort != "medium" {
		t.Fatalf("子の Thinking Level = %+v, want medium（親引き継ぎ）", requests)
	}
}

// TestPresetReasoningEffortAuto はプリセットの auto が親とは区別され子へ渡ることを確認する。
func TestPresetReasoningEffortAuto(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.ReasoningEffort = "medium"
	f.saveModels("opencode-go", provider.Model{ID: "preset-model"})
	f.setPresets(config.SubagentPreset{
		Name:            "自動サブ",
		Provider:        "opencode-go",
		Model:           "preset-model",
		ReasoningEffort: "auto",
		Description:     "モデル既定の思考量を使う",
	})
	f.chat.push(step{text: "通常の応答"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Preset: presetHashForTest(config.SubagentPreset{Name: "自動サブ", Description: "モデル既定の思考量を使う"})}},
	})
	if result.Outcomes[0].Status != subagent.StatusCompleted {
		t.Fatalf("Outcome = %+v", result.Outcomes[0])
	}
	requests := f.chat.Requests()
	if len(requests) == 0 || requests[0].ReasoningEffort != "auto" {
		t.Fatalf("子の Thinking Level = %+v, want auto", requests)
	}
}

// TestPresetReasoningEffortUnsupported は選択モデルで使えない Thinking Level を
// 実行時に拒否することを確認する。
func TestPresetReasoningEffortUnsupported(t *testing.T) {
	f := newFixture(t)
	f.saveModels("opencode-go", provider.Model{
		ID:                 "preset-model",
		ReasoningSupported: new(true),
		ReasoningEfforts:   []string{"low"},
	})
	f.setPresets(config.SubagentPreset{
		Name:            "深いサブ",
		Provider:        "opencode-go",
		Model:           "preset-model",
		ReasoningEffort: "high",
		Description:     "深く考えさせる",
	})

	_, err := f.call(t.Context(), subagent.CallInput{
		Tasks: []subagent.Input{{Task: "レビューしてください", Preset: presetHashForTest(config.SubagentPreset{Name: "深いサブ", Description: "深く考えさせる"})}},
	}, nil)
	if err == nil {
		t.Fatal("使えない Thinking Level がエラーになりませんでした")
	}
	if !strings.Contains(err.Error(), "reasoning_effort") {
		t.Errorf("エラー = %v, reasoning_effort を含みたい", err)
	}
}

// TestModelInheritedFromParent は指定が無いとき親の組を継承することを確認する（§4.4.2）。
func TestModelInheritedFromParent(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "ok"})
	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	if children[0].Provider != f.parent.Provider() || children[0].Model != f.parent.Model() {
		t.Fatalf("provider/model = %s/%s, want %s/%s",
			children[0].Provider, children[0].Model, f.parent.Provider(), f.parent.Model())
	}
	if result.Outcomes[0].Label != "" {
		t.Fatalf("単一実行の label = %q, want 空", result.Outcomes[0].Label)
	}
	if *children[0].Title != "subagent: 既定サブ" {
		t.Fatalf("title = %q, want subagent: 既定サブ", *children[0].Title)
	}
}

// TestProgressIsReducedToOneLine は進捗コールバックが label 付きの 1 行になることを確認する（R-SUB-19）。
func TestProgressIsReducedToOneLine(t *testing.T) {
	f := newFixture(t)
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash",
			`{"command":"echo hi","description":"確認"}`)}},
		step{text: "完了"},
	)
	var mu sync.Mutex
	var events []agent.ToolEvent
	result, err := f.call(t.Context(), subagent.CallInput{
		Tasks: []subagent.Input{{Task: "確認してください", Label: "確認"}},
	}, func(event agent.ToolEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	})
	if err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}
	f.chat.requireDrained(t)
	if len(result.Outcomes) != 1 {
		t.Fatalf("Outcomes = %d 件, want 1", len(result.Outcomes))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 {
		t.Fatal("進捗イベントが 1 件も流れていません")
	}
	found := false
	for _, event := range events {
		if event.Name != subagent.Name {
			t.Fatalf("Name = %q, want %q", event.Name, subagent.Name)
		}
		if event.Phase != agent.ToolStarted {
			t.Fatalf("Phase = %q, want %q", event.Phase, agent.ToolStarted)
		}
		if strings.HasPrefix(event.Summary, "確認 — bash: ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("bash の進捗行がありません: %+v", events)
	}
}

// TestParallelProgressShowsCompletedCount は並列の進捗行に完了数を出すことを確認する（R-SUB-19）。
func TestParallelProgressShowsCompletedCount(t *testing.T) {
	f := newFixture(t)
	// 並列度を 1 にして、起動順と完了数を再現させる。
	f.cfg.Subagent.MaxParallel = 1
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash",
			`{"command":"echo one","description":"確認 1"}`)}},
		step{text: "1 件目の完了"},
		step{toolCalls: []transcript.ToolCall{toolCall("c2", "bash",
			`{"command":"echo two","description":"確認 2"}`)}},
		step{text: "2 件目の完了"},
	)
	var mu sync.Mutex
	var summaries []string
	result, err := f.call(t.Context(), subagent.CallInput{
		Tasks: []subagent.Input{{Task: "1 件目"}, {Task: "2 件目"}},
	}, func(event agent.ToolEvent) {
		if event.Phase != agent.ToolStarted {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		summaries = append(summaries, event.Summary)
	})
	if err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}
	f.chat.requireDrained(t)
	for _, outcome := range result.Outcomes {
		if outcome.Status != subagent.StatusCompleted {
			t.Fatalf("Outcome = %+v, want completed", outcome)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"0/2 — bash: 確認 1", "1/2 — bash: 確認 2"} {
		if !slices.Contains(summaries, want) {
			t.Fatalf("進捗行 %q がありません: %v", want, summaries)
		}
	}
}

// TestParallelTasksPartialFailure は 1 件失敗しても他が完走することを確認する（A59）。
func TestParallelTasksPartialFailure(t *testing.T) {
	f := newFixture(t)
	manager, chats := f.newManagerWithChildScripts(
		[]step{{text: "完了した出力"}},
		[]step{{err: errors.New("モデルが失敗しました")}},
		[]step{{text: "完了した出力"}},
	)
	f.manager = manager

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"}, {Task: "3 件目"},
	}})
	for _, chat := range chats {
		chat.requireDrained(t)
	}
	if len(result.Outcomes) != 3 {
		t.Fatalf("Outcomes = %d 件, want 3（tasks の順）", len(result.Outcomes))
	}
	completed, failed := 0, 0
	for index, outcome := range result.Outcomes {
		if want := fmt.Sprintf("既定サブ-%d", index+1); outcome.Label != want {
			t.Fatalf("%d 件目の label = %q, want %q（tasks の順）", index+1, outcome.Label, want)
		}
		if outcome.ChildSessionID == "" || outcome.ChildTurnID == "" {
			t.Fatalf("%d 件目に子が作られていません: %+v", index+1, outcome)
		}
		switch outcome.Status {
		case subagent.StatusCompleted:
			completed++
		case subagent.StatusFailed:
			failed++
		default:
			t.Fatalf("%d 件目 = %+v, want completed か failed", index+1, outcome)
		}
	}
	if completed != 2 || failed != 1 {
		t.Fatalf("completed = %d, failed = %d, want 2 / 1", completed, failed)
	}
	if result.Failed {
		t.Fatalf("CallResult = %+v, want 一部失敗では Failed にしない", result)
	}
	if children := f.childSessions(t); len(children) != 3 {
		t.Fatalf("子セッション = %d 件, want 3", len(children))
	}
	if runs := f.runs(t); len(runs) != 3 {
		t.Fatalf("subagent_runs = %d 件, want 3", len(runs))
	}

	text := subagent.Format(result)
	header, _, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(header, "[subagent] 3 tasks: ") {
		t.Fatalf("全体ヘッダ = %q", header)
	}
	for _, want := range []string{"2 completed", "1 failed", "### 既定サブ-1 — ", "### 既定サブ-2 — ", "### 既定サブ-3 — "} {
		if !strings.Contains(text, want) {
			t.Fatalf("結果に %q がありません:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "ERROR: モデルが失敗しました") {
		t.Fatalf("失敗したタスクの理由がありません:\n%s", text)
	}
	// 見出しは tasks の順に並ぶ。
	last := -1
	for index := 1; index <= 3; index++ {
		at := strings.Index(text, fmt.Sprintf("### 既定サブ-%d — ", index))
		if at <= last {
			t.Fatalf("見出し 既定サブ-%d の順序が不正です:\n%s", index, text)
		}
		last = at
	}
}

// TestParallelWritersDoNotSerialize は同一 cwd の並列書き込みを止めないことを確認する（A63）。
func TestParallelWritersDoNotSerialize(t *testing.T) {
	f := newFixture(t)
	gate, release := newGate(t)
	// 2 つの子が同じファイルへ書く。ハーネスはロックも直列化もしない（R-SUB-6a）。
	script := []step{
		{block: gate, toolCalls: []transcript.ToolCall{toolCall("w1", "write",
			`{"path":"shared.txt","content":"書き込み"}`)}},
		{text: "書き込み完了"},
	}
	manager, chats := f.newManagerWithChildScripts(script, script)
	f.manager = manager

	// 2 つの子が同時に動いていることを確かめてから書き込みを許可する。
	// 直列化していれば 2 つ目のモデル呼び出しは来ない。
	go func() {
		if !testutil.Eventually(func() bool {
			return len(chats[0].Requests()) > 0 && len(chats[1].Requests()) > 0
		}) {
			t.Error("2 つの子が同時に動いていません（ハーネスが直列化しています）")
		}
		release()
	}()

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"},
	}})
	for _, chat := range chats {
		chat.requireDrained(t)
	}
	for index, outcome := range result.Outcomes {
		if outcome.Status != subagent.StatusCompleted {
			t.Fatalf("%d 件目 = %+v, want completed（並列書き込みを止めない）", index+1, outcome)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.cwd, "shared.txt"))
	if err != nil {
		t.Fatalf("書き込まれたファイルの読み込みに失敗しました: %v", err)
	}
	if string(data) != "書き込み" {
		t.Fatalf("ファイルの内容 = %q, want 書き込み", data)
	}
}

// TestParallelTasksShareMCPTools は並列の全タスクが同じ MCP 一覧を共有することを確認する（A70c）。
func TestParallelTasksShareMCPTools(t *testing.T) {
	f := newFixture(t)
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ALPHA RESULT")
	f.mcp.set(alpha)
	script := []step{
		{toolCalls: []transcript.ToolCall{toolCall("c1", "tool_search", `{"query":"alpha"}`)}},
		{text: "検索した"},
	}
	manager, chats := f.newManagerWithChildScripts(script, script)
	f.manager = manager

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"},
	}})
	for _, chat := range chats {
		chat.requireDrained(t)
	}
	if got := f.mcp.Calls(); got != 1 {
		t.Fatalf("MCPTools 呼び出し = %d 回, want 1（1 回の呼び出しで 1 回だけ取る）", got)
	}
	for index, outcome := range result.Outcomes {
		if outcome.Status != subagent.StatusCompleted {
			t.Fatalf("%d 件目 = %+v, want completed", index+1, outcome)
		}
		messages := f.childMessages(t, outcome.ChildSessionID)
		if !containsMessage(messages, "mcp__docs__alpha") {
			t.Fatalf("%d 件目の検索結果に alpha がありません: %+v", index+1, messages)
		}
	}
}

// TestChildPromptAndContext は子の system プロンプトと <context> を確認する（A69）。
func TestChildPromptAndContext(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "子の応答"})
	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査してください"}}})

	requests := f.chat.Requests()
	if len(requests) == 0 {
		t.Fatal("子のモデル呼び出しがありません")
	}
	request := requests[0]
	if !strings.Contains(request.System, "## Subagent boundary") {
		t.Fatal("境界文が system プロンプトにありません")
	}
	if !strings.Contains(request.System, "parent session "+f.parent.ID()) {
		t.Fatalf("境界文に親セッション ID がありません: %q", request.System)
	}
	if !strings.Contains(request.System, "List every file you changed") {
		t.Fatal("変更ファイルの報告指示が境界文にありません")
	}
	if strings.Contains(request.System, "## Progress updates") {
		t.Fatal("子の system プロンプトに進捗節が残っています")
	}

	if len(request.Messages) == 0 {
		t.Fatal("子の初回メッセージがありません")
	}
	context := request.Messages[0].Content.Text()
	if !strings.Contains(context, "<context>") {
		t.Fatalf("初回メッセージに <context> がありません: %q", context)
	}
	if !strings.Contains(context, "- parent_session: "+f.parent.ID()) {
		t.Fatalf("初回メッセージに parent_session がありません: %q", context)
	}
	if strings.Contains(context, "parent_transcript") {
		t.Fatalf("初回メッセージに parent_transcript があります: %q", context)
	}
	if strings.Contains(context, f.parent.TranscriptPath()) {
		t.Fatalf("初回メッセージに親の transcript のパスがあります: %q", context)
	}

	// 子のスナップショットは進捗ノートとネストを無効にする（§4.4.1）。
	child, err := f.sessions.Open(t.Context(), result.Outcomes[0].ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	snapshot := child.Snapshot()
	if snapshot == nil {
		t.Fatal("子のスナップショットがありません")
	}
	if snapshot.Agent.ProgressUpdates {
		t.Fatal("子のスナップショットで progress_updates が false になっていません")
	}
	if snapshot.Agent.MaxCostUSD != f.cfg.Subagent.MaxCostUSD {
		t.Fatalf("子の max_cost_usd = %v, want %v", snapshot.Agent.MaxCostUSD, f.cfg.Subagent.MaxCostUSD)
	}
	if snapshot.Subagent == nil || snapshot.Subagent.IsEnabled() {
		t.Fatal("子のスナップショットで subagent.enabled が false になっていません")
	}

	// 進捗ノートが子のターン先頭に入らない。
	for _, message := range readTranscript(t, child) {
		if strings.Contains(message.Content.Text(), "Before a long step") {
			t.Fatalf("子の transcript に進捗ノートがあります: %q", message.Content.Text())
		}
	}
}

// TestForegroundRunMarkedNotified は notified_at = ended_at を確認する（A70）。
func TestForegroundRunMarkedNotified(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "ok"})
	f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}
	run := runs[0]
	if run.EndedAt == nil || run.NotifiedAt == nil {
		t.Fatalf("ended_at / notified_at が空です: %+v", run)
	}
	if !run.NotifiedAt.Equal(*run.EndedAt) {
		t.Fatalf("notified_at = %v, ended_at = %v", run.NotifiedAt, run.EndedAt)
	}
}

// TestChildMCPToolsAreCurrent は MCP 一覧が呼び出しごとに取り直されることを確認する（A70c）。
func TestChildMCPToolsAreCurrent(t *testing.T) {
	f := newFixture(t)
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ALPHA RESULT")
	f.mcp.set(alpha)

	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "tool_search", `{"query":"alpha"}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c2", "tool_invoke",
			`{"name":"mcp__docs__alpha","arguments":{"q":"x"}}`)}},
		step{text: "1 回目の完了"},
	)
	first := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "1 回目"}}})
	if calls := len(alpha.Calls()); calls != 1 {
		t.Fatalf("1 回目の MCP 実行 = %d 件, want 1", calls)
	}
	if got := f.mcp.Calls(); got != 1 {
		t.Fatalf("1 回目の MCPTools 呼び出し = %d 回, want 1", got)
	}

	// オプション画面の「接続して更新」の後を模して一覧を差し替える。
	beta := newFakeMCPTool("mcp__docs__beta", "docs", "Beta tool", "BETA RESULT")
	f.mcp.set(beta)
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c3", "tool_search", `{"query":"beta"}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c4", "tool_invoke",
			`{"name":"mcp__docs__beta","arguments":{"q":"y"}}`)}},
		step{text: "2 回目の完了"},
	)
	second := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "2 回目"}}})
	if got := f.mcp.Calls(); got != 2 {
		t.Fatalf("2 回目の MCPTools 呼び出し = %d 回, want 2", got)
	}
	if calls := len(beta.Calls()); calls != 1 {
		t.Fatalf("2 回目の MCP 実行 = %d 件, want 1", calls)
	}

	// 子の tool_search は新しい一覧を索引にしている。
	firstMessages := f.childMessages(t, first.Outcomes[0].ChildSessionID)
	if !containsMessage(firstMessages, "mcp__docs__alpha") {
		t.Fatalf("1 回目の検索結果に alpha がありません: %+v", firstMessages)
	}
	secondMessages := f.childMessages(t, second.Outcomes[0].ChildSessionID)
	if !containsMessage(secondMessages, "mcp__docs__beta") {
		t.Fatalf("2 回目の検索結果に beta がありません: %+v", secondMessages)
	}
	if containsMessage(secondMessages, "BETA RESULT") == false {
		t.Fatalf("2 回目の子に MCP の実行結果がありません: %+v", secondMessages)
	}

	// 1 回の呼び出しの全タスクは同じ一覧を共有する。
	before := f.mcp.Calls()
	f.chat.push(step{text: "タスク 1"}, step{text: "タスク 2"})
	f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "a"}, {Task: "b"}}})
	if got := f.mcp.Calls() - before; got != 1 {
		t.Fatalf("1 回の呼び出しの MCPTools 呼び出し = %d 回, want 1", got)
	}
}

// TestChildToolSearchRoundTrip は子の tool_search → tool_invoke の往復を確認する（A70d）。
func TestChildToolSearchRoundTrip(t *testing.T) {
	f := newFixture(t)
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha search tool", "ALPHA RESULT")
	f.mcp.set(alpha)

	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "tool_search", `{"query":"alpha"}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c2", "tool_search",
			`{"query":"mcp__docs__alpha","detail":"full"}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c3", "tool_invoke",
			`{"name":"mcp__docs__alpha","arguments":{"q":"x"}}`)}},
		step{text: "完了"},
	)
	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	f.chat.requireDrained(t)

	if calls := len(alpha.Calls()); calls != 1 {
		t.Fatalf("MCP の実行 = %d 件, want 1", calls)
	}

	var toolTexts []string
	for _, message := range f.childMessages(t, result.Outcomes[0].ChildSessionID) {
		if message.Role == transcript.RoleTool {
			toolTexts = append(toolTexts, message.Content)
		}
	}
	if len(toolTexts) != 3 {
		t.Fatalf("子のツール結果 = %d 件, want 3: %+v", len(toolTexts), toolTexts)
	}
	if !strings.Contains(toolTexts[0], "mcp__docs__alpha") {
		t.Fatalf("検索結果（names） = %q", toolTexts[0])
	}
	if !strings.Contains(toolTexts[1], `"q":{"type":"string"}`) {
		t.Fatalf("検索結果（full）にスキーマがありません: %q", toolTexts[1])
	}
	if toolTexts[2] != "ALPHA RESULT" {
		t.Fatalf("実行結果 = %q, want ALPHA RESULT", toolTexts[2])
	}
}

// TestChildCannotReachSubagentTool は子から subagent へ到達できないことを確認する（A54 / R-SUB-15b）。
func TestChildCannotReachSubagentTool(t *testing.T) {
	f := newFixture(t)
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "tool_search", `{"query":"subagent"}`)}},
		step{toolCalls: []transcript.ToolCall{toolCall("c2", "tool_invoke",
			`{"name":"subagent","arguments":{"task":"入れ子"}}`)}},
		step{text: "完了"},
	)
	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	f.chat.requireDrained(t)

	messages := f.childMessages(t, result.Outcomes[0].ChildSessionID)
	var toolTexts []string
	for _, message := range messages {
		if message.Role == transcript.RoleTool {
			toolTexts = append(toolTexts, message.Content)
		}
	}
	if len(toolTexts) != 2 {
		t.Fatalf("子のツール結果 = %d 件, want 2: %+v", len(toolTexts), toolTexts)
	}
	if !strings.HasPrefix(toolTexts[0], "ERROR: tool_search: no tool matched") {
		t.Fatalf("検索結果 = %q, want 一致なしのエラー", toolTexts[0])
	}
	if !strings.Contains(toolTexts[1], "unknown tool") {
		t.Fatalf("tool_invoke の結果 = %q, want unknown tool", toolTexts[1])
	}
	if children := f.childSessions(t); len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1（入れ子が起動している）", len(children))
	}
}

// TestChildSessionRejectsSubagentTool は子セッションからの直接呼び出しを拒否する（R-SUB-12）。
func TestChildSessionRejectsSubagentTool(t *testing.T) {
	f := newFixture(t)
	child, err := f.sessions.Create(t.Context(), childSessionInput(f))
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	item := subagent.NewTool(f.manager, child, f.cfg)
	result := f.executeTool(t, item, `{"task":"入れ子"}`)
	if !result.Failed {
		t.Fatalf("子からの subagent 呼び出しが失敗していません: %+v", result)
	}
	if !strings.Contains(result.Text, "subagent cannot be launched from a subagent session") {
		t.Fatalf("結果 = %q", result.Text)
	}
	if children := f.childSessions(t); len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
}

// TestChildCWDIsUsedByTools は子の cwd がツール実行へ渡ることを確認する（R-SUB-24）。
func TestChildCWDIsUsedByTools(t *testing.T) {
	f := newFixture(t)
	work := filepath.Join(f.cwd, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatalf("作業ディレクトリの作成に失敗しました: %v", err)
	}
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ALPHA RESULT")
	f.mcp.set(alpha)

	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "tool_invoke",
			`{"name":"mcp__docs__alpha","arguments":{"q":"x"}}`)}},
		step{text: "完了"},
	)
	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査"}},
		CWD:   "work",
	})

	calls := alpha.Calls()
	if len(calls) != 1 {
		t.Fatalf("MCP の実行 = %d 件, want 1", len(calls))
	}
	if calls[0].CWD != work {
		t.Fatalf("MCP の CWD = %q, want %q", calls[0].CWD, work)
	}
	if calls[0].SessionDir != sessionDir(f.home, result.Outcomes[0].ChildSessionID) {
		t.Fatalf("MCP の SessionDir = %q, want 子セッションのディレクトリ", calls[0].SessionDir)
	}
	children := f.childSessions(t)
	if len(children) != 1 || children[0].CWD != work {
		t.Fatalf("子セッションの cwd = %+v, want %q", children, work)
	}
}

// containsMessage はメッセージ本文に指定の文字列があるかを返す。
func containsMessage(messages []repository.Message, want string) bool {
	for _, message := range messages {
		if strings.Contains(message.Content, want) {
			return true
		}
	}
	return false
}

// childSessionInput は子セッションを直接作る入力。
func childSessionInput(f *fixture) session.CreateInput {
	return session.CreateInput{
		CWD:          f.cwd,
		Provider:     "opencode-go",
		Model:        "parent-model",
		Kind:         repository.KindSubagent,
		ParentID:     f.parent.ID(),
		ParentTurnID: f.turnID,
	}
}

// TestParentStopInterruptsChild は親の停止が子へ伝播することを確認する（A57）。
func TestParentStopInterruptsChild(t *testing.T) {
	f := newFixture(t)
	gate, release := newGate(t)
	f.chat.push(step{block: gate})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	var result *subagent.CallResult
	go func() {
		var err error
		result, err = f.call(ctx, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}}, nil)
		done <- err
	}()
	waitFor(t, func() bool { return len(f.chat.Requests()) > 0 })
	cancel()
	release()
	if err := <-done; err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}

	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusInterrupted || !outcome.Failed {
		t.Fatalf("Outcome = %+v, want interrupted", outcome)
	}
	if outcome.Error != "subagent interrupted" {
		t.Fatalf("Outcome.Error = %q", outcome.Error)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Status != repository.RunInterrupted {
		t.Fatalf("subagent_runs = %+v, want interrupted", runs)
	}
	turn, err := f.repos.Turns.Get(t.Context(), outcome.ChildTurnID)
	if err != nil {
		t.Fatalf("子ターンの取得に失敗しました: %v", err)
	}
	if turn.Status != repository.TurnError {
		t.Fatalf("子ターン = %+v, want error", turn)
	}
	child, err := f.sessions.Open(t.Context(), outcome.ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	readTranscript(t, child)
}

// TestChildDoesNotStopInTime は猶予内に戻らない子を諦めることを確認する（R-SUB-9）。
func TestChildDoesNotStopInTime(t *testing.T) {
	f := newFixture(t)
	f.manager = f.newManagerWith(subagent.Options{
		Startup:     subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 1},
		MCPTools:    f.mcp.list,
		StopTimeout: 100 * time.Millisecond,
	})
	gate, release := newGate(t)
	f.chat.push(step{block: gate})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	var result *subagent.CallResult
	go func() {
		var err error
		result, err = f.call(ctx, subagent.CallInput{Tasks: []subagent.Input{{Task: "止まらない子"}}}, nil)
		done <- err
	}()
	waitFor(t, func() bool { return len(f.chat.Requests()) > 0 })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}

	outcome := result.Outcomes[0]
	if !outcome.Failed || outcome.Error != "subagent did not stop in time" {
		t.Fatalf("Outcome = %+v, want did not stop in time", outcome)
	}
	// run は running のまま残し、起動時回復で interrupted にする（§4.3.5）。
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Status != repository.RunRunning {
		t.Fatalf("subagent_runs = %+v, want running", runs)
	}
	// セマフォと進捗は解放済みで、次の呼び出しは動く。
	f.chat.push(step{text: "2 件目の応答"})
	second := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "2 件目"}}})
	if second.Outcomes[0].Status != subagent.StatusCompleted {
		t.Fatalf("2 件目 = %+v, want completed", second.Outcomes[0])
	}

	// 放棄した子は起動時回復の対象。開いたゲートで後片付けさせ、終了と競わせない。
	release()
	waitFor(t, func() bool {
		turn, err := f.repos.Turns.Get(t.Context(), outcome.ChildTurnID)
		return err == nil && turn.Status != repository.TurnRunning
	})
}

// TestAbandonedChildProgressIsMuted は猶予内に戻らなかった子の進捗を以後流さないことを
// 確認する（R-SUB-9）。
func TestAbandonedChildProgressIsMuted(t *testing.T) {
	f := newFixture(t)
	f.manager = f.newManagerWith(subagent.Options{
		Startup:     subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 1},
		MCPTools:    f.mcp.list,
		StopTimeout: 100 * time.Millisecond,
	})
	gate, release := newGate(t)
	// 1 回目で bash を実行して進捗を 1 件流し、2 回目のモデル呼び出しで止まったままになる。
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash",
			`{"command":"echo hi","description":"確認"}`)}},
		step{block: gate},
	)
	var mu sync.Mutex
	var events []agent.ToolEvent
	onTool := func(event agent.ToolEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	var result *subagent.CallResult
	go func() {
		var err error
		result, err = f.call(ctx, subagent.CallInput{Tasks: []subagent.Input{{Task: "止まらない子"}}}, onTool)
		done <- err
	}()
	// 2 回目のモデル呼び出しに入るまで待つ（子はそこで止まったままになる）。
	waitFor(t, func() bool { return len(f.chat.Requests()) >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}

	outcome := result.Outcomes[0]
	if !outcome.Failed || outcome.Error != "subagent did not stop in time" {
		t.Fatalf("Outcome = %+v, want did not stop in time", outcome)
	}
	mu.Lock()
	before := len(events)
	mu.Unlock()
	if before == 0 {
		t.Fatal("停止前の進捗イベントが 1 件も流れていません")
	}

	// ゲートを開いて子を戻す。無効化後の子の進捗は親へ届かない。
	release()
	waitFor(t, func() bool {
		turn, err := f.repos.Turns.Get(t.Context(), outcome.ChildTurnID)
		return err == nil && turn.Status != repository.TurnRunning
	})
	mu.Lock()
	after := len(events)
	mu.Unlock()
	if after != before {
		t.Fatalf("無効化後の進捗イベント = %d 件, want 0 件: %+v", after-before, events[before:])
	}
}

// TestChildUsesMaxDurationResolverNotParentLimit は子が親の agent.max_duration_m を
// 継承せず、ライブの MaxDurationResolver を参照することを確認する。
func TestChildUsesMaxDurationResolverNotParentLimit(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.MaxDurationMin = 1
	f.cfg.Subagent.MaxDurationMin = 30
	called := 0
	f.manager.SetMaxDurationResolver(func() int {
		called++
		return 0
	})
	f.chat.push(step{text: "完了"})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusCompleted || outcome.Failed {
		t.Fatalf("Outcome = %+v, want completed", outcome)
	}
	if called == 0 {
		t.Fatal("SetMaxDurationResolver で差し込んだ getter が呼ばれていません")
	}
	// 子セッションのスナップショット JSON に max_duration_m が含まれないことも確認。
	child, err := f.sessions.Open(t.Context(), outcome.ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	raw, err := config.MarshalSnapshot(child.Snapshot())
	if err != nil {
		t.Fatalf("MarshalSnapshot に失敗しました: %v", err)
	}
	if strings.Contains(raw, "max_duration_m") {
		t.Fatalf("子のスナップショットに max_duration_m が含まれています: %s", raw)
	}
}

// TestChildStopsAtMaxCost は子の max_cost_usd で停止することを確認する（R-SUB-10）。
func TestChildStopsAtMaxCost(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.MaxCostUSD = 0.5
	f.chat.push(step{text: "コスト上限前の応答",
		usage: &provider.Usage{PromptTokens: 10, Cost: 1.0, CostKnown: true}})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	outcome := result.Outcomes[0]
	if outcome.Status != subagent.StatusStoppedMaxCost || !outcome.Failed {
		t.Fatalf("Outcome = %+v, want stopped_max_cost", outcome)
	}
	if !outcome.CostKnown || outcome.CostUSD != 1.0 {
		t.Fatalf("Outcome のコスト = %+v", outcome)
	}
	runs := f.runs(t)
	if len(runs) != 1 || runs[0].Status != repository.RunStopped {
		t.Fatalf("subagent_runs = %+v, want stopped", runs)
	}
	if !strings.HasPrefix(subagent.Format(result), "[subagent: 既定サブ] stopped (max_cost) in ") {
		t.Fatalf("Format() = %q", subagent.Format(result))
	}
}

// TestCallBudgetSkipsRemainingTasks は合算コスト超過で未起動タスクを skipped にする（A64）。
func TestCallBudgetSkipsRemainingTasks(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.CallMaxCostUSD = 0.01
	// 並列度を 1 にして、1 件目の完了後に残りの起動判定を行う（R-SUB-11）。
	f.cfg.Subagent.MaxParallel = 1
	f.chat.push(step{text: "1 件目の応答",
		usage: &provider.Usage{PromptTokens: 10, Cost: 3.0, CostKnown: true}})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"}, {Task: "3 件目"},
	}})
	if len(result.Outcomes) != 3 {
		t.Fatalf("Outcomes = %d 件, want 3", len(result.Outcomes))
	}
	if status := result.Outcomes[0].Status; status != subagent.StatusCompleted {
		t.Fatalf("1 件目 = %q, want completed（最初の 1 件は必ず起動する）", status)
	}
	for index, outcome := range result.Outcomes[1:] {
		if outcome.Status != subagent.StatusSkipped || outcome.Failed {
			t.Fatalf("%d 件目 = %+v, want skipped", index+2, outcome)
		}
		if outcome.ChildSessionID != "" || outcome.ChildTurnID != "" {
			t.Fatalf("%d 件目に子が作られています: %+v", index+2, outcome)
		}
	}
	if !result.BudgetExceeded || !result.Failed {
		t.Fatalf("CallResult = %+v, want budget exceeded", result)
	}
	if result.BudgetUsed != 3.0 || result.BudgetLimit != 0.01 {
		t.Fatalf("予算 = %v / %v, want 3.0 / 0.01", result.BudgetUsed, result.BudgetLimit)
	}
	if result.BudgetByCalls {
		t.Fatalf("CallResult = %+v, want コスト由来の超過（コストはすべて既知）", result)
	}
	if children := f.childSessions(t); len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	if runs := f.runs(t); len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}

	text := subagent.Format(result)
	want := "[subagent] 3 tasks: 1 completed, 2 skipped · budget exceeded ($3.00 / $0.01)"
	if lines := strings.Split(text, "\n"); lines[0] != want {
		t.Fatalf("全体ヘッダ = %q, want %q", lines[0], want)
	}
	if !strings.Contains(text, "### 既定サブ-2 — skipped (call budget exceeded)\n### 既定サブ-3") {
		t.Fatalf("skipped の見出しがありません:\n%s", text)
	}
}

// TestCallBudgetCountsModelCalls はコスト不明時に max_calls_per_call を使う（R-SUB-11）。
func TestCallBudgetCountsModelCalls(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.MaxCallsPerCall = 1
	// 並列度を 1 にして、1 件目の完了後に残りの起動判定を行う（R-SUB-11）。
	f.cfg.Subagent.MaxParallel = 1
	// コスト不明の子が 2 回モデルを呼び、合算が上限を超える。
	f.chat.push(
		step{toolCalls: []transcript.ToolCall{toolCall("c1", "bash",
			`{"command":"echo hi","description":"確認"}`)}},
		step{text: "1 件目の応答"},
	)

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"},
	}})
	if result.Outcomes[0].Status != subagent.StatusCompleted || result.Outcomes[0].Calls != 2 {
		t.Fatalf("1 件目 = %+v, want completed で 2 calls", result.Outcomes[0])
	}
	if result.Outcomes[1].Status != subagent.StatusSkipped {
		t.Fatalf("2 件目 = %+v, want skipped", result.Outcomes[1])
	}
	if !result.BudgetExceeded {
		t.Fatalf("CallResult = %+v, want budget exceeded", result)
	}
	if result.BudgetUsed != 0 {
		t.Fatalf("BudgetUsed = %v, want 0（コストは不明）", result.BudgetUsed)
	}
	if !result.BudgetByCalls || result.BudgetCalls != 2 || result.BudgetCallsLimit != 1 {
		t.Fatalf("予算 = %+v, want 呼び出し回数 2 / 1", result)
	}
}

// TestCallBudgetUsesCallsWhenCostUnknown はコスト不明の子が混ざるとコスト上限を
// 使わず、max_calls_per_call だけで判定することを確認する（R-SUB-11）。
func TestCallBudgetUsesCallsWhenCostUnknown(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.CallMaxCostUSD = 0.5
	f.cfg.Subagent.MaxCallsPerCall = 2
	// 並列度を 1 にして、子の完了ごとに合算を判定する（R-SUB-11）。
	f.cfg.Subagent.MaxParallel = 1
	// 1 件目はコスト不明（1 call）、2 件目はコスト既知でコスト上限超え（1 call）。
	// コスト上限は併用しないので 3 件目までは起動し、4 件目は呼び出し回数で skipped になる。
	f.chat.push(
		step{text: "1 件目の応答"},
		step{text: "2 件目の応答",
			usage: &provider.Usage{PromptTokens: 10, Cost: 3.0, CostKnown: true}},
		step{text: "3 件目の応答"},
	)

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{
		{Task: "1 件目"}, {Task: "2 件目"}, {Task: "3 件目"}, {Task: "4 件目"},
	}})
	if len(result.Outcomes) != 4 {
		t.Fatalf("Outcomes = %d 件, want 4", len(result.Outcomes))
	}
	for index := range 3 {
		if status := result.Outcomes[index].Status; status != subagent.StatusCompleted {
			t.Fatalf("%d 件目 = %q, want completed（コスト上限は適用しない）", index+1, status)
		}
	}
	if outcome := result.Outcomes[3]; outcome.Status != subagent.StatusSkipped {
		t.Fatalf("4 件目 = %+v, want skipped", outcome)
	}
	if !result.BudgetExceeded || !result.Failed {
		t.Fatalf("CallResult = %+v, want budget exceeded", result)
	}
	if !result.BudgetByCalls || result.BudgetCalls != 3 || result.BudgetCallsLimit != 2 {
		t.Fatalf("予算 = %+v, want 呼び出し回数 3 / 2", result)
	}
	header, _, _ := strings.Cut(subagent.Format(result), "\n")
	want := "[subagent] 4 tasks: 3 completed, 1 skipped · budget exceeded (calls: 3 / 2)"
	if header != want {
		t.Fatalf("全体ヘッダ = %q, want %q", header, want)
	}
}

// TestUsageIsolated は子の利用量が親のターンへ混ざらないことを確認する（A62）。
func TestUsageIsolated(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "子の応答", usage: &provider.Usage{
		PromptTokens: 100, CompletionTokens: 50, CostKnown: true, Cost: 0.5,
	}})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	outcome := result.Outcomes[0]
	if outcome.Usage.PromptTokens != 100 || outcome.Usage.CompletionTokens != 50 {
		t.Fatalf("Outcome.Usage = %+v", outcome.Usage)
	}

	childTurn, err := f.repos.Turns.Get(t.Context(), outcome.ChildTurnID)
	if err != nil {
		t.Fatalf("子ターンの取得に失敗しました: %v", err)
	}
	if childTurn.PromptTokens != 100 || childTurn.CompletionTokens != 50 {
		t.Fatalf("子ターンの利用量 = %+v", childTurn)
	}

	parentTurn, err := f.repos.Turns.Get(t.Context(), f.turnID)
	if err != nil {
		t.Fatalf("親ターンの取得に失敗しました: %v", err)
	}
	if parentTurn.PromptTokens != 0 || parentTurn.CompletionTokens != 0 || parentTurn.CostUSD != nil {
		t.Fatalf("親ターンに子の利用量が混ざっています: %+v", parentTurn)
	}
}

// TestOutputTruncatedToParentOutputs は切り詰めと全文保存を確認する（A58 / R-SUB-18）。
func TestOutputTruncatedToParentOutputs(t *testing.T) {
	f := newFixture(t)
	body := strings.Repeat("長い子の出力です。", 500)
	f.chat.push(step{text: body})

	built, err := tool.Build(tool.BuildInput{
		MCP:        []tool.Tool{f.newTool()},
		InvokeOnly: []string{subagent.Name},
	})
	if err != nil {
		t.Fatalf("tool.Build が失敗しました: %v", err)
	}
	result, err := built.Registry.Execute(t.Context(), "tool_invoke", `{"name":"subagent","arguments":{"task":"長い出力を返して","preset":"`+defaultPresetHash()+`"}}`, tool.ExecContext{
		CWD:            f.parent.CWD(),
		SessionDir:     f.parent.Dir(),
		Turn:           1,
		TurnID:         f.turnID,
		Seq:            1,
		OutputMaxChars: 100,
	})
	if err != nil {
		t.Fatalf("ツールの実行に失敗しました: %v", err)
	}
	if !result.Truncated {
		t.Fatalf("切り詰められていません: %q", result.Text)
	}
	want := filepath.Join(f.parent.Dir(), "outputs", "1-1-subagent.txt")
	if result.FullOutputPath != want {
		t.Fatalf("FullOutputPath = %q, want %q", result.FullOutputPath, want)
	}
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("全文の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(data), "[subagent: 既定サブ] completed in ") {
		t.Fatalf("全文にヘッダがありません: %.200s", data)
	}
	if !strings.Contains(string(data), body) {
		t.Fatalf("全文に子の出力がありません: %.200s", data)
	}
	if strings.Contains(result.Text, body) {
		t.Fatalf("返す本文に全文が残っています: %q", result.Text)
	}
	if !strings.Contains(result.Text, "…[truncated; full output: "+want+"]") {
		t.Fatalf("返す本文に全文のパスがありません: %q", result.Text)
	}
}

// TestCallBudgetExceededOnSingleTask は単一実行でも予算超過をヘッダに出す（R-SUB-11）。
func TestCallBudgetExceededOnSingleTask(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.CallMaxCostUSD = 0.5
	f.chat.push(step{text: "本文", usage: &provider.Usage{PromptTokens: 10, Cost: 3, CostKnown: true}})

	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})
	if result.Outcomes[0].Status != subagent.StatusCompleted {
		t.Fatalf("Outcome = %+v, want completed", result.Outcomes[0])
	}
	if !result.BudgetExceeded || !result.Failed {
		t.Fatalf("CallResult = %+v, want budget exceeded で Failed", result)
	}
	lines := strings.Split(subagent.Format(result), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "[subagent: 既定サブ] completed in ") ||
		!strings.HasSuffix(lines[0], "· 1 calls · $3.0000 · budget exceeded ($3.00 / $0.50)") {
		t.Fatalf("ヘッダ = %q, want budget exceeded 付き", lines[0])
	}
	if lines[1] != "本文" {
		t.Fatalf("本文 = %q, want そのまま", lines[1])
	}
}

// TestRunPassesModelProtocols は子のモデル protocol が NewChat の Options へ渡ることを確認する（A95）。
func TestRunPassesModelProtocols(t *testing.T) {
	f := newFixture(t)
	// models.json にモデル単位 protocol を保存する。
	f.saveModels("opencode-go",
		provider.Model{ID: "resp-model", Protocol: "openai-responses"},
		provider.Model{ID: "chat-model"},
	)
	f.setPresets(config.SubagentPreset{Name: "既定サブ", Provider: "opencode-go", Model: "resp-model", Description: "テスト既定"})
	var capturedOpts provider.Options
	var captured bool
	f.manager = f.newManagerWith(subagent.Options{
		Startup:  subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 4},
		MCPTools: f.mcp.list,
		NewChat: func(_ string, _ config.ProviderConfig, opts provider.Options) (agent.Streamer, error) {
			capturedOpts = opts
			captured = true
			return f.chat, nil
		},
	})
	f.chat.push(step{text: "子の最終メッセージ"})

	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Label: "調査", Preset: defaultPresetHash()}},
	})
	if len(result.Outcomes) != 1 || result.Outcomes[0].Failed {
		t.Fatalf("Outcome = %+v, want completed", result.Outcomes)
	}
	if !captured {
		t.Fatal("NewChat が呼ばれていません")
	}
	if got := capturedOpts.ModelProtocols["resp-model"]; got != "openai-responses" {
		t.Errorf("ModelProtocols[resp-model] = %q, want openai-responses", got)
	}
	if _, ok := capturedOpts.ModelProtocols["chat-model"]; ok {
		t.Errorf("protocol の無い chat-model が ModelProtocols に含まれています: %v", capturedOpts.ModelProtocols)
	}
}
