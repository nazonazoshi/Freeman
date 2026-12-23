package agent_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// TestRunTurnAppendsInjectedMessageBeforeNextCall は実行中の差し込みがターンを止めず、
// 次のモデル呼び出し直前に [user] 付きの user メッセージとして追記されることを固定する（R-AGT-9）。
func TestRunTurnAppendsInjectedMessageBeforeNextCall(t *testing.T) {
	f := newFixture(t)
	f.toolStep("調べます", toolCall("call_1", "echo hello"))
	f.textStep("差し込みを反映しました")

	a := f.newAgent()
	// 1 回目のモデル呼び出しの間に差し込む。2 回目の入力に載っていることを見る。
	f.chat.pushBeforeFirst(func(req provider.Request) {
		if err := f.session.Inject(transcript.TextContent("追加の指示です")); err != nil {
			t.Errorf("差し込みに失敗しました: %v", err)
		}
	})
	outcome := f.runTurn(t.Context(), a, "テストして")

	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	messages := readMessages(t, f.session)
	index := slices.IndexFunc(messages, func(message transcript.Message) bool {
		return strings.Contains(message.Content.Text(), "追加の指示です")
	})
	if index < 0 {
		t.Fatalf("差し込みメッセージが transcript にありません: %+v", messages)
	}
	if !strings.HasPrefix(messages[index].Content.Text(), transcript.InjectPrefix) {
		t.Errorf("差し込みの接頭辞がありません: %q", messages[index].Content.Text())
	}
	if !transcript.IsNote(messages[index]) {
		t.Error("差し込みがターン境界として扱われています")
	}
	if index != len(messages)-3 {
		t.Errorf("差し込みの位置 = %d, want %d（ツール結果の後・次回ステータス行の前）: %+v",
			index, len(messages)-3, messages)
	}

	// 2 回目のモデル呼び出しに差し込みが入っている。
	requests := f.chat.Requests()
	if len(requests) < 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2 以上", len(requests))
	}
	second := requests[len(requests)-1].Messages
	if !slices.ContainsFunc(second, func(message transcript.Message) bool {
		return strings.Contains(message.Content.Text(), "追加の指示です")
	}) {
		t.Error("差し込みが 2 回目のモデル入力に含まれていません")
	}
	if turn := f.turn(t, outcome.TurnID); turn.Status != repository.TurnReplied {
		t.Errorf("DB のターン状態 = %s, want replied", turn.Status)
	}
}

// TestInjectedMessageKeepsTurnCount は差し込みがターン数を増やさないことを固定する。
func TestInjectedMessageKeepsTurnCount(t *testing.T) {
	f := newFixture(t)
	f.textStep("1 回目")
	a := f.newAgent()
	f.runTurn(t.Context(), a, "最初")

	turns, err := f.repos.Turns.ListBySession(t.Context(), f.session.ID())
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if len(turns) != 1 {
		t.Fatalf("ターン数 = %d, want 1", len(turns))
	}
}

// TestInjectRejectsEmptyMessage は空の差し込みを拒否することを固定する。
func TestInjectRejectsEmptyMessage(t *testing.T) {
	f := newFixture(t)
	if err := f.session.Inject(transcript.TextContent("")); err == nil {
		t.Fatal("空の差し込みが受け付けられました")
	}
	if f.session.HasInjected() {
		t.Error("空の差し込みが積まれています")
	}
}

// TestInjectedMessageUsesUserPrefix は差し込みの変換を固定する。
func TestInjectedMessageUsesUserPrefix(t *testing.T) {
	message := session.InjectedMessage(transcript.TextContent("続けて"))
	if message.Role != transcript.RoleUser {
		t.Errorf("Role = %q", message.Role)
	}
	if message.Content.Text() != transcript.InjectPrefix+" 続けて" {
		t.Errorf("Content = %q", message.Content.Text())
	}
	parts := session.InjectedMessage(transcript.PartsContent(
		transcript.Part{Type: "text", Text: "本文"},
	))
	if !parts.Content.IsParts() || !strings.HasPrefix(parts.Content.Text(), transcript.InjectPrefix) {
		t.Errorf("part 配列の差し込み = %+v", parts)
	}
}

// TestRunTurnReportsInjectAppliedWithID は取り込み完了時にクライアントIDつきで
// 通知されることを固定する。画面はこの通知で保留中表示を本編へ確定させる。
func TestRunTurnReportsInjectAppliedWithID(t *testing.T) {
	f := newFixture(t)
	f.toolStep("調べます", toolCall("call_1", "echo hello"))
	f.textStep("差し込みを反映しました")

	a := f.newAgent()
	f.chat.pushBeforeFirst(func(req provider.Request) {
		if err := f.session.InjectWithID("inject-applied-1", transcript.TextContent("追加の指示です")); err != nil {
			t.Errorf("差し込みに失敗しました: %v", err)
		}
	})
	outcome := f.runTurn(t.Context(), a, "テストして")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("Status = %s, want replied（Error: %s）", outcome.Status, outcome.Error)
	}
	applied := f.events.Applied()
	if len(applied) != 1 || !slices.Equal(applied[0], []string{"inject-applied-1"}) {
		t.Fatalf("Applied = %v, want [[inject-applied-1]]", applied)
	}
}

// TestRunTurnFailedDoesNotReportInjectApplied は失敗ターンで未消費差込を取り込み完了として通知しない。
func TestRunTurnFailedDoesNotReportInjectApplied(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{startErr: errors.New("provider failed")})
	a := f.newAgent()
	f.chat.pushBeforeFirst(func(req provider.Request) {
		if err := f.session.InjectWithID("inject-failed-1", transcript.TextContent("捨てる")); err != nil {
			t.Errorf("差し込みに失敗しました: %v", err)
		}
	})
	outcome := f.runTurn(t.Context(), a, "テストして")
	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error（Error: %s）", outcome.Status, outcome.Error)
	}
	if applied := f.events.Applied(); len(applied) != 0 {
		t.Fatalf("Applied = %v, want 空（失敗時は取り込み完了として通知しない）", applied)
	}
}
