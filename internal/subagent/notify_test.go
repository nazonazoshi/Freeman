package subagent_test

import (
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/subagent"
)

// TestNotifyOnAsyncFinish は async 完了時に notifier が呼ばれ、
// DB は notified_at=NULL のまま（確定は追記成功後）であることを確認する（A72 / T2-05）。
func TestNotifyOnAsyncFinish(t *testing.T) {
	f := newFixture(t)
	got := make(chan subagent.Notification, 1)
	f.manager.SetNotifier(func(parentID string, n subagent.Notification) {
		got <- n
	})
	f.chat.push(step{text: "調査結果"})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
	// Exec 内の notifyFinished は WaitTurn 後に呼ばれるため、通知コールバックを待つ。
	var n subagent.Notification
	select {
	case n = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("notifier が呼ばれませんでした")
	}
	select {
	case extra := <-got:
		t.Fatalf("notifier 呼び出しが複数あります: %+v", extra)
	default:
	}
	if n.RunID != oc.RunID || n.ParentSessionID != f.parent.ID() {
		t.Errorf("通知 = %+v", n)
	}
	if !strings.Contains(n.Text, oc.RunID) || !strings.Contains(n.Text, "completed") {
		t.Errorf("通知本文 = %q", n.Text)
	}
	if strings.Contains(n.Text, "調査結果") {
		t.Error("通知に子の出力本文が含まれています")
	}

	// DB は notified_at=NULL のまま（追記成功後にだけ確定する）。
	rows := f.runsList(t)
	if len(rows) != 1 || rows[0].NotifiedAt != nil {
		t.Fatalf("通知確定前の DB 行 = %+v", rows)
	}
	// MarkNotified で確定できる。
	if _, err := f.manager.MarkNotified(t.Context(), []string{oc.RunID}); err != nil {
		t.Fatalf("MarkNotified に失敗しました: %v", err)
	}
	rows = f.runsList(t)
	if rows[0].NotifiedAt == nil {
		t.Error("MarkNotified 後に notified_at が入っていません")
	}
	if rows[0].Status != repository.RunCompleted {
		t.Errorf("status = %q", rows[0].Status)
	}
}

// TestPendingNotifications は idle 時の drain 用に未通知分を組み立てることを確認する（§6.6）。
func TestPendingNotifications(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "結果"})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}

	pending := f.manager.PendingNotifications(t.Context(), f.parent.ID())
	if len(pending) != 1 || pending[0].RunID != oc.RunID {
		t.Fatalf("PendingNotifications = %+v", pending)
	}
	if !strings.Contains(pending[0].Text, oc.RunID) {
		t.Errorf("drain 本文 = %q", pending[0].Text)
	}

	// 確定後は空になる。
	if _, err := f.manager.MarkNotified(t.Context(), []string{oc.RunID}); err != nil {
		t.Fatalf("MarkNotified に失敗しました: %v", err)
	}
	if pending := f.manager.PendingNotifications(t.Context(), f.parent.ID()); len(pending) != 0 {
		t.Errorf("確定後の pending = %+v, want 空", pending)
	}

	// foreground run は pending に現れない（notified_at が入るため）。
	f.chat.push(step{text: "同期結果"})
	if _, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "同期で"}}}, nil); err != nil {
		t.Fatalf("foreground に失敗しました: %v", err)
	}
	if pending := f.manager.PendingNotifications(t.Context(), f.parent.ID()); len(pending) != 0 {
		t.Errorf("foreground 後の pending = %+v, want 空", pending)
	}
}
