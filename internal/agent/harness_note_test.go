package agent_test

import (
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"freeman/internal/agent"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// TestRunTurnAppendsHarnessNote は実行中のハーネスノートが次のモデル呼び出し直前に
// [harness] 付きで追記され、確定コールバックが run ID で呼ばれることを固定する（第2期 §6.3）。
func TestRunTurnAppendsHarnessNote(t *testing.T) {
	f := newFixture(t)
	var delivered []string
	f.chat.push(step{text: "1 回目の応答", toolCalls: nil})
	// toolStep 経由にしないのは、本文のみ応答でもノート継続条件で次反復へ進むため。
	f.textStep("ノートを受けました")

	a, err := agent.New(agent.Options{
		Session: f.session,
		Chat:    f.chat,
		Config:  f.cfg,
		Models:  provider.NewModelsStore(f.home),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnHarnessNotesDelivered: func(ids []string) {
			delivered = append(delivered, ids...)
		},
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	// 1 回目のモデル呼び出しの間にノートを差し込む。
	f.chat.pushBeforeFirst(func(provider.Request) {
		if err := f.session.InjectHarnessNote("sub_test0001", "subagent sub_test0001 (x) completed in 1.0s."); err != nil {
			t.Errorf("ノート差し込みに失敗しました: %v", err)
		}
	})
	outcome := f.runTurn(t.Context(), a, "テスト")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	messages := readMessages(t, f.session)
	idx := slices.IndexFunc(messages, func(m transcript.Message) bool {
		return strings.Contains(m.Content.Text(), "sub_test0001")
	})
	if idx < 0 {
		t.Fatalf("ノートが transcript にありません: %+v", messages)
	}
	if !strings.HasPrefix(messages[idx].Content.Text(), "[harness] ") {
		t.Errorf("ノートの接頭辞 = %q", messages[idx].Content.Text())
	}
	if len(delivered) != 1 || delivered[0] != "sub_test0001" {
		t.Errorf("確定コールバック = %v, want [sub_test0001]", delivered)
	}
	// 継続条件により 2 回目のモデル呼び出しが走っている。
	requests := f.chat.Requests()
	if len(requests) < 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2 以上", len(requests))
	}
}
