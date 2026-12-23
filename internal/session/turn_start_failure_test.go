package session_test

import (
	"os"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// TestStartTurnFailureEndsRunningRow は開始に失敗したターンが running のまま残らないことを確認する。
//
// running の行が残ると、そのセッションは以後「ターンが実行中」として送信を受け付けなくなる。
func TestStartTurnFailureEndsRunningRow(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	// transcript をディレクトリへ置き換え、追記（Sync）を失敗させる。
	replaceTranscriptWithDirectory(t, s)

	if _, err := s.StartTurn(ctx, transcript.TextContent("失敗するターン")); err == nil {
		t.Fatal("StartTurn が失敗しませんでした")
	}

	turns := f.turns(t, s.ID())
	if len(turns) != 1 {
		t.Fatalf("ターン数 = %d, want 1", len(turns))
	}
	turn := turns[0]
	if turn.Status != repository.TurnError {
		t.Fatalf("ターンの状態 = %q, want %q", turn.Status, repository.TurnError)
	}
	if turn.EndedAt == nil {
		t.Fatal("ターンの終了時刻が確定していません")
	}
	if turn.Error == nil || *turn.Error == "" {
		t.Fatal("ターンのエラー文が空です")
	}

	// メッセージの投影も残っていない。
	if messages := f.messages(t, s.ID()); len(messages) != 0 {
		t.Fatalf("メッセージ数 = %d, want 0", len(messages))
	}

	// 失敗後も同じセッションで再びターンを開始できる。
	if err := os.Remove(s.TranscriptPath()); err != nil {
		t.Fatalf("transcript の削除に失敗しました: %v", err)
	}
	if err := os.WriteFile(s.TranscriptPath(), nil, 0o600); err != nil {
		t.Fatalf("transcript の作成に失敗しました: %v", err)
	}
	next, err := s.StartTurn(ctx, transcript.TextContent("次のターン"))
	if err != nil {
		t.Fatalf("失敗後の StartTurn が失敗しました: %v", err)
	}
	if next.Status != repository.TurnRunning {
		t.Fatalf("次のターンの状態 = %q, want %q", next.Status, repository.TurnRunning)
	}
}
