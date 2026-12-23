package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/testutil"
)

// TestCancelFollowup は待機中の追記を取り消せ、取り消した項目が実行されないことを固定する。
// キューに無い ID の取消は 409。
func TestCancelFollowup(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	defer func() {
		close(gate)
		waitTurnFinished(t, f, started.Turn.ID)
	}()
	queued, err := f.service.Followup(t.Context(), sess.ID(), "取り消す追記", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if err := f.service.CancelFollowup(t.Context(), sess.ID(), queued.FollowupID); err != nil {
		t.Fatalf("CancelFollowup が失敗しました: %v", err)
	}
	if items := f.service.Followups(sess.ID()); len(items) != 0 {
		t.Fatalf("取消後もキューが残っています: %+v", items)
	}
	var appErr *apperr.Error
	if err := f.service.CancelFollowup(t.Context(), sess.ID(), queued.FollowupID); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindConflict {
		t.Fatalf("無い項目の取消 = %v, want 409", err)
	}
	if err := f.service.CancelFollowup(t.Context(), "missing", queued.FollowupID); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindNotFound {
		t.Fatalf("存在しないセッションの取消 = %v, want 404", err)
	}
}

// TestFollowupRunsAfterRunningTurn は実行中の追記が終了直後に次のターンとして
// 実行されることを固定する（R-AGT-10）。
func TestFollowupRunsAfterRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"最初の応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	// 実行中に追記すると、開始はせずキューへ積まれる。
	queued, err := f.service.Followup(t.Context(), sess.ID(), "2 回目", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if queued == nil || queued.Turn != nil || queued.FollowupID == "" {
		t.Fatalf("実行中の追記の応答 = %+v（待機として積まれるべき）", queued)
	}
	if items := f.service.Followups(sess.ID()); len(items) != 1 || items[0].Text != "2 回目" {
		t.Fatalf("追記キュー = %+v", items)
	}

	// 1 ターン目の終了で、キューが次のターンとして開始される。
	close(gate)
	waitTurnFinished(t, f, started.Turn.ID)

	finished := testutil.Eventually(func() bool {
		turns, err := f.service.Turns(t.Context(), sess.ID())
		if err != nil {
			t.Fatalf("ターンの取得に失敗しました: %v", err)
		}
		if len(turns) != 2 || turns[1].Status == "running" {
			return false
		}
		if turns[1].UserText != "2 回目" {
			t.Errorf("2 ターン目の user_text = %q", turns[1].UserText)
		}
		if items := f.service.Followups(sess.ID()); len(items) != 0 {
			t.Errorf("実行後もキューが残っています: %+v", items)
		}
		return true
	})
	if !finished {
		t.Fatal("追記キューのターンが実行されませんでした")
	}
}

// TestFollowupStartsImmediatelyWhenIdle は実行中でない追記がその場で始まることを固定する。
func TestFollowupStartsImmediatelyWhenIdle(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"応答"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Followup(t.Context(), sess.ID(), "すぐ実行", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if started == nil || started.Turn == nil || started.Turn.ID == "" {
		t.Fatalf("実行中でない追記が開始されませんでした: %+v", started)
	}
	waitTurnFinished(t, f, started.Turn.ID)
}

// TestFollowupValidatesInput は追記の入力検証を固定する。
func TestFollowupValidatesInput(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"応答"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")
	ctx := t.Context()

	var appErr *apperr.Error
	if _, err := f.service.Followup(ctx, sess.ID(), "  ", nil); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindValidation {
		t.Fatalf("空の追記 = %v, want 422", err)
	}
	if _, err := f.service.Followup(ctx, "missing", "本文", nil); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindNotFound {
		t.Fatalf("存在しないセッションへの追記 = %v, want 404", err)
	}
}

// TestFollowupQueueLimit はキューの上限を固定する。
func TestFollowupQueueLimit(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "実行中")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	defer func() {
		close(gate)
		waitTurnFinished(t, f, started.Turn.ID)
	}()
	for i := range 16 {
		if _, err := f.service.Followup(t.Context(), sess.ID(), "追記", nil); err != nil {
			t.Fatalf("%d 件目の追記が失敗しました: %v", i+1, err)
		}
	}
	var appErr *apperr.Error
	if _, err := f.service.Followup(t.Context(), sess.ID(), "超過", nil); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindConflict {
		t.Fatalf("上限超過の追記 = %v, want 409", err)
	}
}

// waitTurnFinished はターンの終端確定を待つ。
func waitTurnFinished(t *testing.T, f *fixture, turnID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := f.runs.WaitTurn(ctx, turnID); err != nil {
		t.Fatalf("ターンの終端確定を待てませんでした: %v", err)
	}
}

// TestFollowupRecoversMissedFinishNotification は「busy 判定 → push」の間にターンが
// 終わって終了通知を取り逃しても、次の Followup の push 後の再確認で排水されることを固定する。
func TestFollowupRecoversMissedFinishNotification(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"最初の応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	// 1 件目を積んでから、終了通知を落とす（競合で StartFollowup が空のキューを
	// 見た状況と同じく、キューが残ったまま誰も起動しない）。
	if _, err := f.service.Followup(t.Context(), sess.ID(), "2 回目", nil); err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	f.runs.SetOnFinish(nil)
	close(gate)
	waitTurnFinished(t, f, started.Turn.ID)
	if items := f.service.Followups(sess.ID()); len(items) != 1 {
		t.Fatalf("終了通知を落とした後も待機キューが残る想定です: %+v", items)
	}

	// 次の Followup は busy でないため、push 後の再確認でキューを排水する。
	queued, err := f.service.Followup(t.Context(), sess.ID(), "3 回目", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if queued == nil || queued.FollowupID == "" {
		t.Fatalf("追記の応答 = %+v", queued)
	}

	executed := testutil.Eventually(func() bool {
		turns, err := f.service.Turns(t.Context(), sess.ID())
		if err != nil {
			t.Fatalf("ターンの取得に失敗しました: %v", err)
		}
		return len(turns) == 2 && turns[1].UserText == "2 回目"
	})
	if !executed {
		t.Fatal("取り逃した終了通知の追記が実行されませんでした")
	}
}

// TestFollowupStartsAfterQueuedTurnFinishes は待機中の項目が残っているときに
// 直接開始せず、順序を守ってキュー経由で実行されることを固定する。
func TestFollowupStartsAfterQueuedTurnFinishes(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if _, err := f.service.Followup(t.Context(), sess.ID(), "2 回目", nil); err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	// 実行中の間に、さらに追記する。待機中の項目があれば即時開始しない。
	second, err := f.service.Followup(t.Context(), sess.ID(), "3 回目", nil)
	if err != nil {
		t.Fatalf("2 件目の Followup が失敗しました: %v", err)
	}
	if second == nil || second.FollowupID == "" {
		t.Fatalf("2 件目の追記の応答 = %+v", second)
	}
	if items := f.service.Followups(sess.ID()); len(items) != 2 {
		t.Fatalf("待機キュー = %+v", items)
	}
	close(gate)
	waitTurnFinished(t, f, started.Turn.ID)

	// 1 件目が実行されると、2 件目は待機のまま残る（1 ターンずつ実行）。
	kept := testutil.Eventually(func() bool {
		items := f.service.Followups(sess.ID())
		return len(items) == 1 && items[0].Text == "3 回目"
	})
	if !kept {
		t.Fatalf("2 件目の追記が待機しませんでした: %+v", f.service.Followups(sess.ID()))
	}
}

// TestFollowupRequeuesOnStartFailure は開始に失敗した項目が破棄されず、
// キューへ戻って実行されることを固定する（429 など一時的な失敗でメッセージを失わない）。
func TestFollowupRequeuesOnStartFailure(t *testing.T) {
	f := newFixture(t, 1)
	// 実行枠を 1 本にし、別セッションのターンで埋めたまま追記を受け付ける。
	blocked := make(chan struct{})
	server := sseServer(t, []string{"応答"}, blocked, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	other := f.createSession("model-a")
	blocker, err := f.service.Start(t.Context(), other.ID(), "枠を埋める")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	queued, err := f.service.Followup(t.Context(), sess.ID(), "実行枠が空いてから実行", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if queued == nil || queued.Turn != nil || queued.FollowupID == "" {
		t.Fatalf("追記の応答 = %+v（待機として積まれるべき）", queued)
	}
	// 実行枠が空くと、失敗した項目が再キューされて実行される。
	close(blocked)
	waitTurnFinished(t, f, blocker.Turn.ID)

	// 実行枠が空くと、再キューした項目が 1 ターンとして実行される。
	requeued := testutil.EventuallyWithin(15*time.Second, func() bool {
		turns, err := f.service.Turns(t.Context(), sess.ID())
		if err != nil {
			t.Fatalf("ターンの取得に失敗しました: %v", err)
		}
		if len(turns) != 1 || turns[0].Status == "running" {
			return false
		}
		if !strings.Contains(turns[0].UserText, "実行枠が空いてから実行") {
			t.Errorf("実行された追記 = %q", turns[0].UserText)
		}
		if items := f.service.Followups(sess.ID()); len(items) != 0 {
			t.Errorf("実行後も待機キューが残っています: %+v", items)
		}
		return true
	})
	if !requeued {
		t.Fatalf("失敗した追記が再キューされて実行されませんでした: %+v", f.service.Followups(sess.ID()))
	}
}
