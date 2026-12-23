package agent_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/session"
	"freeman/internal/testutil"
	"freeman/internal/transcript"
)

// modelTraceLines はトレースからモデル呼び出しの行だけを取り出す。
func modelTraceLines(lines []map[string]any) []map[string]any {
	models := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if line["type"] == "model" {
			models = append(models, line)
		}
	}
	return models
}

// TestCachePrefixHashStableAcrossTurns は A6 を確認する。
//
// system + tools + 初回ユーザーメッセージのハッシュが、通常ターンの全モデル呼び出しで
// 一致し、cache_break_reason が記録されないことを固定する。
func TestCachePrefixHashStableAcrossTurns(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	f.textStep("続けます")
	f.textStep("完了しました")

	a := f.newAgent()
	for _, text := range []string{"最初の依頼", "次の依頼", "最後の依頼"} {
		if outcome := f.runTurn(t.Context(), a, text); outcome.Status != "replied" {
			t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
		}
	}

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 3 {
		t.Fatalf("モデル呼び出しのトレース = %d 行, want 3", len(models))
	}
	first, _ := models[0]["prefix_sha256"].(string)
	if len(first) != 64 {
		t.Fatalf("prefix_sha256 が SHA-256 ではありません: %q", first)
	}
	for index, line := range models {
		if got, _ := line["prefix_sha256"].(string); got != first {
			t.Errorf("%d 回目の prefix_sha256 = %q, want %q", index+1, got, first)
		}
		if reason, ok := line["cache_break_reason"]; ok {
			t.Errorf("%d 回目に cache_break_reason が記録されています: %v", index+1, reason)
		}
	}
}

// TestCacheBreakReasonRecordedOnExternalEdit は R-CCH-5 を確認する。
//
// モデルが transcript の初回ユーザーメッセージを編集すると、次のモデル呼び出しで
// プレフィックスのハッシュが変わり、理由がトレースへ記録される。
func TestCacheBreakReasonRecordedOnExternalEdit(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	a := f.newAgent()
	if outcome := f.runTurn(t.Context(), a, "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("1 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	first := modelTraceLines(readTrace(t, f.session))
	before := first[len(first)-1]["prefix_sha256"].(string)

	// モデルによる transcript の編集を模す。初回ユーザーメッセージを短く書き換える。
	messages := readMessages(t, f.session)
	if len(messages) == 0 || messages[0].Role != transcript.RoleUser {
		t.Fatalf("初回ユーザーメッセージがありません: %+v", messages)
	}
	messages[0].Content = transcript.TextContent("編集後の依頼")
	writeTranscript(t, f.session, messages)

	f.textStep("編集を反映しました")
	if outcome := f.runTurn(t.Context(), a, "続き"); outcome.Status != "replied" {
		t.Fatalf("2 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	models := modelTraceLines(readTrace(t, f.session))
	last := models[len(models)-1]
	if got := last["prefix_sha256"].(string); got == before {
		t.Errorf("外部編集後も prefix_sha256 が同じです: %q", got)
	}
	if got := last["cache_break_reason"]; got != "transcript_external_edit" {
		t.Errorf("cache_break_reason = %v, want transcript_external_edit", got)
	}
}

// TestCacheBreakReasonSurvivesNewAgent はターンごとにエージェントを作り直しても
// 直前ターンのプレフィックスを trace.jsonl から引き継ぐことを確認する。
func TestCacheBreakReasonSurvivesNewAgent(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	if outcome := f.runTurn(t.Context(), f.newAgent(), "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("1 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	messages := readMessages(t, f.session)
	messages[0].Content = transcript.TextContent("書き換えた依頼")
	writeTranscript(t, f.session, messages)

	f.textStep("反映しました")
	if outcome := f.runTurn(t.Context(), f.newAgent(), "続き"); outcome.Status != "replied" {
		t.Fatalf("2 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	models := modelTraceLines(readTrace(t, f.session))
	if got := models[len(models)-1]["cache_break_reason"]; got != "transcript_external_edit" {
		t.Errorf("cache_break_reason = %v, want transcript_external_edit", got)
	}
}

// TestCacheMetricsRecordedAcrossTurns は A7 のトレース側の条件を確認する。
//
// 2 ターン目以降にキャッシュ読取トークンが返る場合、トレースにキャッシュ指標が残る。
// 実プロバイダでの確認は API キーが必要なため、ここではモックで trace.jsonl の記録を固定する。
func TestCacheMetricsRecordedAcrossTurns(t *testing.T) {
	f := newFixture(t)
	for index := 1; index <= 4; index++ {
		f.chat.push(step{
			text:  fmt.Sprintf("応答 %d", index),
			usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 10, CachedTokens: 60},
		})
	}
	a := f.newAgent()
	for index := 1; index <= 4; index++ {
		if outcome := f.runTurn(t.Context(), a, fmt.Sprintf("依頼 %d", index)); outcome.Status != "replied" {
			t.Fatalf("%d ターン目の Status = %s（Error: %s）", index, outcome.Status, outcome.Error)
		}
	}

	models := modelTraceLines(readTrace(t, f.session))
	if len(models) != 4 {
		t.Fatalf("モデル呼び出しのトレース = %d 行, want 4", len(models))
	}
	prefix := models[0]["prefix_sha256"]
	for index, line := range models {
		if line["prefix_sha256"] != prefix {
			t.Errorf("%d ターン目の prefix_sha256 が違います: %v", index+1, line["prefix_sha256"])
		}
		usage, ok := line["usage"].(map[string]any)
		if !ok {
			t.Fatalf("%d ターン目に usage がありません", index+1)
		}
		if cached, _ := usage["cached_tokens"].(float64); cached != 60 {
			t.Errorf("%d ターン目の cached_tokens = %v, want 60", index+1, usage["cached_tokens"])
		}
		if _, ok := line["cache_break_reason"]; ok {
			t.Errorf("%d ターン目に不要な cache_break_reason があります", index+1)
		}
	}
}

// TestCompactionKeepsCachePrefixStable は R-AGT-11 と R-CCH-1 を確認する。
//
// ターン先頭のコンパクションで古いツール結果を省略しても、system + tools + 初回
// ユーザーメッセージのハッシュが変わらず、cache_break_reason も記録されないことを固定する。
func TestCompactionKeepsCachePrefixStable(t *testing.T) {
	f := newFixture(t)
	// 古いツール結果を残すため、2 ターン目で大きい出力を積んでから 3 ターン目に入る。
	f.toolStep("調べます", toolCall("call_1", testutil.ToolHelperCommand("seq", "4000")))
	f.textStep("1 回目")
	f.textStep("2 回目")

	a := f.newAgent()
	if outcome := f.runTurn(t.Context(), a, "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	// コンパクションを有効にし、直近だけ残す設定にする。
	f.cfg.Agent.Compaction = config.CompactionConfig{Enabled: true, KeepRecentTokens: 1}
	b := f.newAgent()
	if outcome := f.runTurn(t.Context(), b, "次の依頼"); outcome.Status != "replied" {
		t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	messages := readMessages(t, f.session)
	compacted := 0
	for _, message := range messages {
		if message.Role == transcript.RoleTool && session.IsCompacted(message.Content.Text()) {
			compacted++
		}
	}
	if compacted == 0 {
		t.Fatal("古いツール結果が省略されていません")
	}

	models := modelTraceLines(readTrace(t, f.session))
	first, _ := models[0]["prefix_sha256"].(string)
	for index, line := range models {
		if got, _ := line["prefix_sha256"].(string); got != first {
			t.Errorf("%d 回目の prefix_sha256 = %q, want %q（コンパクションで変わっている）", index+1, got, first)
		}
		if reason, ok := line["cache_break_reason"]; ok {
			t.Errorf("%d 回目に cache_break_reason が記録されています: %v", index+1, reason)
		}
	}
}

// TestMCPRefreshKeepsCachePrefix は MCP の索引が更新されても tools 配列が固定で、
// プレフィックスも cache_break_reason も変わらないことを確認する（A-TS-3 / D-TS-6）。
func TestMCPRefreshKeepsCachePrefix(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	if outcome := f.runTurn(t.Context(), f.newAgentWithExtraTools(mcpTool()), "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("1 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	// 2 ターン目は検索索引に MCP ツールが増えた状態（ホット反映相当）で実行する。
	extra := fakeMCPTool{name: "mcp__docs__read_page", server: "docs", transport: "http", tool: "read_page"}
	f.textStep("反映しました")
	if outcome := f.runTurn(t.Context(), f.newAgentWithExtraTools(mcpTool(), extra), "続き"); outcome.Status != "replied" {
		t.Fatalf("2 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	models := modelTraceLines(readTrace(t, f.session))
	last := models[len(models)-1]
	if got, ok := last["cache_break_reason"]; ok {
		t.Errorf("cache_break_reason = %v, want 記録なし（索引の更新はプレフィックスを変えない）", got)
	}
	if first, second := models[0]["prefix_sha256"], last["prefix_sha256"]; first != second {
		t.Errorf("索引の更新で prefix_sha256 が変わりました: %v / %v", first, second)
	}
}

// TestCacheBreakReasonUnknownForOldTrace は tools_sha256 を持たない旧トレースからの
// 再開で、理由を断定せず unknown にすることを確認する（R-CCH-5）。
func TestCacheBreakReasonUnknownForOldTrace(t *testing.T) {
	f := newFixture(t)
	f.textStep("了解しました")
	if outcome := f.runTurn(t.Context(), f.newAgentWithExtraTools(mcpTool()), "最初の依頼"); outcome.Status != "replied" {
		t.Fatalf("1 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	// 旧形式のトレースに置き換える（tools_sha256 を落とし、prefix_sha256 だけ残す）。
	path := filepath.Join(f.session.Dir(), "trace.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("トレースの読み込みに失敗しました: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	trimmed := make([]string, 0, len(lines))
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err == nil {
			delete(entry, "tools_sha256")
			encoded, err := json.Marshal(entry)
			if err != nil {
				t.Fatalf("トレースの変換に失敗しました: %v", err)
			}
			trimmed = append(trimmed, string(encoded))
			continue
		}
		trimmed = append(trimmed, line)
	}
	if err := os.WriteFile(path, []byte(strings.Join(trimmed, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("トレースの書き込みに失敗しました: %v", err)
	}

	// 初回ユーザーメッセージを書き換えてプレフィックスを変える。
	messages := readMessages(t, f.session)
	messages[0].Content = transcript.TextContent("書き換えた依頼")
	writeTranscript(t, f.session, messages)

	f.textStep("反映しました")
	if outcome := f.runTurn(t.Context(), f.newAgentWithExtraTools(mcpTool()), "続き"); outcome.Status != "replied" {
		t.Fatalf("2 ターン目の Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}
	models := modelTraceLines(readTrace(t, f.session))
	if got := models[len(models)-1]["cache_break_reason"]; got != "unknown" {
		t.Errorf("cache_break_reason = %v, want unknown", got)
	}
}

// TestEmergencyCompactionWithinSingleTurn は 1 ターン中に閾値を超えたとき緊急コンパクションが働き、
// クールダウン中は連発せず、キャッシュ対象プレフィックスも維持されることを確認する。
func TestEmergencyCompactionWithinSingleTurn(t *testing.T) {
	f := newFixture(t)
	// seq 2000 は成功時に末尾 200 行（約 1,100 文字）へ切り詰められるため、
	// KeepRecentTokens=350（1,400 文字）で直近 1 件だけ残る。
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		ThresholdTokens:  10_000,
		ReserveTokens:    2_000,
		KeepRecentTokens: 350,
	}

	// 1 回目: 閾値未満の usage で大きいツール結果を 1 つ積む。
	f.chat.push(step{
		text:      "1 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_1", testutil.ToolHelperCommand("seq", "2000"))},
		usage:     &provider.Usage{PromptTokens: 4_000, CompletionTokens: 100},
	})
	// 2 回目: 閾値超過の usage でさらに大きいツール結果を積む → 3 回目の直前に緊急圧縮が走る。
	f.chat.push(step{
		text:      "2 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_2", testutil.ToolHelperCommand("seq", "2000"))},
		usage:     &provider.Usage{PromptTokens: 12_000, CompletionTokens: 100},
	})
	// 3 回目: クールダウン内（12,100 + 20,000 未満）の usage でツール結果を積む → 再圧縮は走らない。
	f.chat.push(step{
		text:      "3 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_3", testutil.ToolHelperCommand("seq", "2000"))},
		usage:     &provider.Usage{PromptTokens: 15_000, CompletionTokens: 100},
	})
	// 4 回目: 最終応答。
	f.chat.push(step{
		text:  "完了",
		usage: &provider.Usage{PromptTokens: 16_000, CompletionTokens: 100},
	})

	a := f.newAgent()
	if outcome := f.runTurn(t.Context(), a, "長い 1 ターンを実行して"); outcome.Status != "replied" {
		t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	// 3 回目のリクエスト送信時点で call_1 は省略済み、4 回目時点では call_2 がまだ省略されていない（クールダウン）。
	reqs := f.chat.Requests()
	if len(reqs) != 4 {
		t.Fatalf("モデル呼び出し回数 = %d, want 4", len(reqs))
	}
	req3Tools := toolMessagesOf(reqs[2].Messages)
	if len(req3Tools) != 2 {
		t.Fatalf("3 回目のツール結果数 = %d, want 2", len(req3Tools))
	}
	if !session.IsCompacted(req3Tools[0].Content.Text()) {
		t.Errorf("3 回目リクエストの古いツール結果 call_1 が緊急圧縮されていません: %q", req3Tools[0].Content.Text())
	}
	if session.IsCompacted(req3Tools[1].Content.Text()) {
		t.Errorf("3 回目リクエストの直近ツール結果 call_2 まで圧縮されています")
	}

	req4Tools := toolMessagesOf(reqs[3].Messages)
	if len(req4Tools) != 3 {
		t.Fatalf("4 回目のツール結果数 = %d, want 3", len(req4Tools))
	}
	if session.IsCompacted(req4Tools[1].Content.Text()) {
		t.Errorf("クールダウン中なのに call_2 が再圧縮されています")
	}

	// [harness] コンパクション通知は 1 回だけ。
	noteCount := 0
	for _, msg := range readMessages(t, f.session) {
		if strings.Contains(msg.Content.Text(), session.CompactNote()) {
			noteCount++
		}
	}
	if noteCount != 1 {
		t.Errorf("コンパクション通知回数 = %d, want 1", noteCount)
	}

	// キャッシュ対象プレフィックスは壊れない。
	models := modelTraceLines(readTrace(t, f.session))
	first, _ := models[0]["prefix_sha256"].(string)
	for index, line := range models {
		if got, _ := line["prefix_sha256"].(string); got != first {
			t.Errorf("%d 回目の prefix_sha256 = %q, want %q", index+1, got, first)
		}
		if reason, ok := line["cache_break_reason"]; ok {
			t.Errorf("%d 回目に cache_break_reason が記録されています: %v", index+1, reason)
		}
	}
}

// TestEmergencyCompactionDisabledWarnsOnce は compaction.enabled=false のとき
// 閾値超過でも自動省略せず、警告ノートを 1 ターン 1 回だけ追記することを確認する。
func TestEmergencyCompactionDisabledWarnsOnce(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          false,
		ThresholdTokens:  10_000,
		ReserveTokens:    2_000,
		KeepRecentTokens: 1,
	}
	f.chat.push(step{
		text:      "1 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_1", testutil.ToolHelperCommand("seq", "2000"))},
		usage:     &provider.Usage{PromptTokens: 12_000, CompletionTokens: 100},
	})
	f.chat.push(step{
		text:      "2 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_2", testutil.ToolHelperCommand("seq", "2000"))},
		usage:     &provider.Usage{PromptTokens: 15_000, CompletionTokens: 100},
	})
	f.chat.push(step{text: "完了"})

	a := f.newAgent()
	if outcome := f.runTurn(t.Context(), a, "無効時の確認"); outcome.Status != "replied" {
		t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	warnCount := 0
	for _, msg := range readMessages(t, f.session) {
		if msg.Role == transcript.RoleTool && session.IsCompacted(msg.Content.Text()) {
			t.Errorf("enabled=false なのにツール出力が省略されました: %+v", msg)
		}
		if strings.Contains(msg.Content.Text(), "自動コンパクションは無効です") {
			warnCount++
		}
	}
	if warnCount != 1 {
		t.Errorf("無効時の警告ノート回数 = %d, want 1", warnCount)
	}
}

// TestEmergencyCompactionNoToolOutputWarnsOnce は省略可能なツール結果が無いまま
// 閾値を超えたとき、警告ノートを 1 回だけ追記することを確認する。
func TestEmergencyCompactionNoToolOutputWarnsOnce(t *testing.T) {
	f := newFixture(t)
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		ThresholdTokens:  10_000,
		ReserveTokens:    2_000,
		KeepRecentTokens: 20_000,
	}
	f.chat.push(step{
		text:      "1 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_1", "echo hi")},
		usage:     &provider.Usage{PromptTokens: 12_000, CompletionTokens: 100},
	})
	f.chat.push(step{
		text:      "2 回目",
		toolCalls: []transcript.ToolCall{toolCall("call_2", "echo hi2")},
		usage:     &provider.Usage{PromptTokens: 40_000, CompletionTokens: 100},
	})
	f.chat.push(step{text: "完了"})

	a := f.newAgent()
	if outcome := f.runTurn(t.Context(), a, "ツール出力なし超過の確認"); outcome.Status != "replied" {
		t.Fatalf("Status = %s（Error: %s）", outcome.Status, outcome.Error)
	}

	warnCount := 0
	for _, msg := range readMessages(t, f.session) {
		if strings.Contains(msg.Content.Text(), "省略可能な古いツール出力がありません") {
			warnCount++
		}
	}
	if warnCount != 1 {
		t.Errorf("ツール出力なし時の警告ノート回数 = %d, want 1", warnCount)
	}
}
