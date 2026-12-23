package agent_test

import (
	"testing"

	"freeman/internal/transcript"
)

// TestAssistantMessageStoresReasoning は tool_calls 応答と本文応答の
// 各 assistant メッセージに、provider / model 付きで推論内容が保存されることを確認する。
// （wrapUp 応答は internal/agent の TestMaxDurationWrapUpErrorAndEmpty で確認する。）
func TestAssistantMessageStoresReasoning(t *testing.T) {
	f := newFixture(t)
	a := f.newAgent()

	// 1 回目: tool_calls 応答（推論内容つき）。
	f.chat.push(step{
		text:           "調べます",
		toolCalls:      []transcript.ToolCall{toolCall("call_1", "pwd")},
		reasoning:      "まず現在地を確認する",
		reasoningField: "reasoning_content",
	})
	// 2 回目: 本文だけの応答（推論内容つき）。
	f.chat.push(step{
		text:           "カレントディレクトリです",
		reasoning:      "結果をそのまま伝える",
		reasoningField: "reasoning",
	})

	f.runTurn(t.Context(), a, "pwd を実行して")

	messages := readMessages(t, f.session)
	var assistantWithTools, assistantText *transcript.Message
	for index := range messages {
		message := &messages[index]
		if message.Role != transcript.RoleAssistant {
			continue
		}
		if len(message.ToolCalls) > 0 && assistantWithTools == nil {
			assistantWithTools = message
		}
		if len(message.ToolCalls) == 0 && assistantText == nil {
			assistantText = message
		}
	}
	if assistantWithTools == nil || assistantText == nil {
		t.Fatalf("assistant メッセージが揃っていません: %+v", messages)
	}

	for name, message := range map[string]*transcript.Message{
		"tool_calls 応答": assistantWithTools,
		"本文応答":          assistantText,
	} {
		reasoning := message.Reasoning
		if reasoning == nil {
			t.Fatalf("%sに推論内容が保存されていません", name)
		}
		if reasoning.Text == "" || reasoning.Field == "" {
			t.Errorf("%sの推論内容が不完全です: %+v", name, reasoning)
		}
		if reasoning.Provider != "opencode-go" {
			t.Errorf("%sの provider = %q, want opencode-go", name, reasoning.Provider)
		}
		if reasoning.Model != "kimi-k3" {
			t.Errorf("%sの model = %q, want kimi-k3", name, reasoning.Model)
		}
	}
}

// TestAssistantMessageWithoutReasoning は推論内容が無い応答で従来どおり
// reasoning を付けないことを確認する。
func TestAssistantMessageWithoutReasoning(t *testing.T) {
	f := newFixture(t)
	a := f.newAgent()

	f.chat.push(step{text: "回答だけ"})

	f.runTurn(t.Context(), a, "こんにちは")

	for _, message := range readMessages(t, f.session) {
		if message.Role == transcript.RoleAssistant && message.Reasoning != nil {
			t.Errorf("推論内容が無いのに保存されています: %+v", message.Reasoning)
		}
	}
}

// TestReplayedReasoningSentToProvider は保存した推論内容が、同じプロバイダ・モデルへの
// 次のモデル呼び出しで送られることを確認する。
func TestReplayedReasoningSentToProvider(t *testing.T) {
	f := newFixture(t)
	a := f.newAgent()

	f.chat.push(step{
		text:           "調べます",
		toolCalls:      []transcript.ToolCall{toolCall("call_1", "pwd")},
		reasoning:      "確認しよう",
		reasoningField: "reasoning_content",
	})
	f.chat.push(step{text: "できました"})

	f.runTurn(t.Context(), a, "pwd を実行して")

	requests := f.chat.Requests()
	if len(requests) < 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2 以上", len(requests))
	}
	// 2 回目のリクエストに、1 回目の推論内容が reasoning_content で付いているはず。
	// provider.Request の Messages は transcript.Message なので直接確認する。
	second := requests[1].Messages
	found := false
	for _, message := range second {
		if message.Role != transcript.RoleAssistant || message.Reasoning == nil {
			continue
		}
		found = true
		if message.Reasoning.Text != "確認しよう" {
			t.Errorf("推論内容 = %q, want 確認しよう", message.Reasoning.Text)
		}
		if message.Reasoning.Field != "reasoning_content" {
			t.Errorf("field = %q, want reasoning_content", message.Reasoning.Field)
		}
	}
	if !found {
		t.Error("2 回目のリクエストに推論内容が含まれていません")
	}
}
