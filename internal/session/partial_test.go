package session_test

import (
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// TestSaveAssistantPartialIsReplacedByFinalAppend は部分保存が確定内容で上書きされることを
// 固定する（R-SES-4）。transcript は確定時にだけ書かれる。
func TestSaveAssistantPartialIsReplacedByFinalAppend(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("こんにちは"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if err := s.SaveAssistantPartial(ctx, turn.ID, "partial"); err != nil {
		t.Fatalf("SaveAssistantPartial が失敗しました: %v", err)
	}

	messages := f.messages(t, s.ID())
	if len(messages) != 2 {
		t.Fatalf("メッセージ数 = %d, want 2", len(messages))
	}
	partial := messages[1]
	if partial.Role != transcript.RoleAssistant || partial.Content != "partial" {
		t.Fatalf("部分保存の内容 = %+v", partial)
	}
	if partial.TurnID == nil || *partial.TurnID != turn.ID {
		t.Fatalf("部分保存のターン = %v, want %s", partial.TurnID, turn.ID)
	}
	// 部分保存は transcript へ書かない。
	if items := readMessages(t, s); len(items) != 1 {
		t.Fatalf("transcript の項目数 = %d, want 1", len(items))
	}

	if _, err := s.Append(ctx, turn.ID, assistantMessage("final text")); err != nil {
		t.Fatalf("確定の追記に失敗しました: %v", err)
	}
	messages = f.messages(t, s.ID())
	if len(messages) != 2 {
		t.Fatalf("確定後のメッセージ数 = %d, want 2", len(messages))
	}
	if messages[1].Content != "final text" {
		t.Fatalf("確定後の内容 = %q, want final text", messages[1].Content)
	}
	items := readMessages(t, s)
	if len(items) != 2 || items[1].Content.Text() != "final text" {
		t.Fatalf("transcript の確定内容 = %+v", items)
	}

	// 再読込（Open）でも確定内容が見える。
	reopened, err := f.manager.Open(ctx, s.ID())
	if err != nil {
		t.Fatalf("セッションの再読込に失敗しました: %v", err)
	}
	messages = f.messages(t, reopened.ID())
	if len(messages) != 2 || messages[1].Content != "final text" {
		t.Fatalf("再読込後の会話 = %+v", messages)
	}
}

// TestSaveAssistantPartialStaysVisibleWithoutFinalAppend は中断時の部分保存が表示に残ることを固定する。
func TestSaveAssistantPartialStaysVisibleWithoutFinalAppend(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("中断テスト"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if err := s.SaveAssistantPartial(ctx, turn.ID, "途中まで"); err != nil {
		t.Fatalf("SaveAssistantPartial が失敗しました: %v", err)
	}
	if err := s.Interrupt(ctx, turn.ID, "利用者が停止しました"); err != nil {
		t.Fatalf("Interrupt が失敗しました: %v", err)
	}
	messages := f.messages(t, s.ID())
	if len(messages) != 2 || messages[1].Content != "途中まで" {
		t.Fatalf("中断後の会話 = %+v", messages)
	}
	if items := readMessages(t, s); len(items) != 1 {
		t.Fatalf("transcript の項目数 = %d, want 1", len(items))
	}
}

// TestRebuildProjectionKeepsRunningPartial は transcript の投影を作り直しても
// 実行中の部分保存が表示に残ることを固定する（R-SES-4）。
//
// 会話画面の再読込は別の Session を開く。ターンは transcript を書いた直後に
// transcript_hash を更新するため、その間に再読込が走ると「外部編集あり」と見なされ、
// 投影の作り直し（全削除＋再挿入）が走る。部分保存は transcript に行を持たないので、
// 退避しないとこの作り直しで消える。
func TestRebuildProjectionKeepsRunningPartial(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("再投影テスト"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if err := s.SaveAssistantPartial(ctx, turn.ID, "実行中の本文"); err != nil {
		t.Fatalf("SaveAssistantPartial が失敗しました: %v", err)
	}
	// transcript は書けたが transcript_hash がまだ古い状態を、古いハッシュを書き戻して再現する。
	if err := f.repos.Sessions.SetTranscriptHash(ctx, s.ID(), "stale", time.Now()); err != nil {
		t.Fatalf("transcript_hash の書き戻しに失敗しました: %v", err)
	}
	// 別の Session（会話画面の再読込に相当）が同期し、投影を作り直す。
	reopened, err := f.manager.Open(ctx, s.ID())
	if err != nil {
		t.Fatalf("セッションの再読込に失敗しました: %v", err)
	}

	messages := f.messages(t, reopened.ID())
	if len(messages) != 2 {
		t.Fatalf("再投影後のメッセージ数 = %d, want 2: %+v", len(messages), messages)
	}
	if messages[0].Role != transcript.RoleUser {
		t.Fatalf("再投影後の user 行 = %+v", messages[0])
	}
	if messages[1].Content != "実行中の本文" {
		t.Fatalf("再投影後の部分保存 = %+v, want 実行中の本文", messages[1])
	}
	if messages[1].TurnID == nil || *messages[1].TurnID != turn.ID {
		t.Fatalf("部分保存のターン = %v, want %s", messages[1].TurnID, turn.ID)
	}

	// 確定時は同じ位置を置き換え、部分保存の行は残らない。
	if _, err := s.Append(ctx, turn.ID, assistantMessage("確定本文")); err != nil {
		t.Fatalf("確定の追記に失敗しました: %v", err)
	}
	messages = f.messages(t, s.ID())
	if len(messages) != 2 || messages[1].Content != "確定本文" {
		t.Fatalf("確定後の会話 = %+v", messages)
	}
}

// TestOpenRepairsBrokenProjection は履歴編集で壊れた投影が開き直しで直ることを固定する。
//
// 高速パス（ハッシュ一致）では投影を作り直さないため、壊れた投影が残り続ける。
// 先頭部分が transcript と食い違う場合は再構築する。
func TestOpenRepairsBrokenProjection(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("壊れた投影テスト"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, assistantMessage("確定本文")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	// 投影だけを壊す（seq=1 の行を別内容に上書きする）。
	if _, err := f.repos.Messages.Upsert(ctx, repository.Message{
		SessionID: s.ID(), Seq: 1, Role: transcript.RoleAssistant, Content: "幽霊行",
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("幽霊行の投入に失敗しました: %v", err)
	}
	reopened, err := f.manager.Open(ctx, s.ID())
	if err != nil {
		t.Fatalf("Open に失敗しました: %v", err)
	}
	messages := f.messages(t, reopened.ID())
	if len(messages) != 2 {
		t.Fatalf("開き直し後のメッセージ数 = %d, want 2: %+v", len(messages), messages)
	}
	if messages[1].Content != "確定本文" {
		t.Fatalf("開き直し後の投影 = %+v, want 確定本文", messages[1])
	}
}
