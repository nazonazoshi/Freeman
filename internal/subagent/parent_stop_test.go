package subagent_test

import (
	"context"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/transcript"
)

// TestStopByParentTurnStopsAsyncChild は親ターン停止時に非同期の子も止まることを確認する（R-SUB-9）。
func TestStopByParentTurnStopsAsyncChild(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "長引く", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "止める"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]

	// scriptedChat は ctx を見ないため、停止後に台本を解放して子を戻す。
	if stopped := f.manager.StopByParentTurn(t.Context(), f.turnID); stopped != 1 {
		t.Fatalf("止めた run 数 = %d, want 1", stopped)
	}
	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}

	rows := f.runsList(t)
	if len(rows) == 0 || rows[0].Status != repository.RunInterrupted {
		t.Fatalf("親停止後の子のステータス = %+v, want interrupted", rows)
	}
	if rows[0].EndedAt == nil {
		t.Fatalf("子の run が終端確定していません: %+v", rows[0])
	}

	// 2 回目は対象が無いため 0 を返す（冪等）。
	if stopped := f.manager.StopByParentTurn(t.Context(), f.turnID); stopped != 0 {
		t.Fatalf("2 回目の止めた run 数 = %d, want 0", stopped)
	}
}

// TestStopByParentTurnOtherTurn は別のターンが起動した子を止めないことを確認する。
func TestStopByParentTurnOtherTurn(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "調べました"})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	if err := f.runMgr.WaitTurn(t.Context(), res.Outcomes[0].ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
	if stopped := f.manager.StopByParentTurn(t.Context(), "turn_other"); stopped != 0 {
		t.Fatalf("別ターンの止めた run 数 = %d, want 0", stopped)
	}
	rows := f.runsList(t)
	if len(rows) == 0 || rows[0].Status != repository.RunCompleted {
		t.Fatalf("子のステータス = %+v, want completed", rows)
	}
}

// TestStopByParentTurnNoRuns は子の無いターンで何もしないことを確認する。
func TestStopByParentTurnNoRuns(t *testing.T) {
	f := newFixture(t)
	if stopped := f.manager.StopByParentTurn(t.Context(), f.turnID); stopped != 0 {
		t.Fatalf("止めた run 数 = %d, want 0", stopped)
	}
	if stopped := f.manager.StopByParentTurn(t.Context(), ""); stopped != 0 {
		t.Fatalf("空のターン ID の止めた run 数 = %d, want 0", stopped)
	}
}

// TestStopRunningStopsAsyncChild は親ターンに依存せず、実行中の非同期の子を止めることを確認する（R-SUB-9）。
func TestStopRunningStopsAsyncChild(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "長引く", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "止める"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]

	if stopped := f.manager.StopRunning(t.Context()); stopped != 1 {
		t.Fatalf("止めた run 数 = %d, want 1", stopped)
	}
	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
	rows := f.runsList(t)
	if len(rows) == 0 || rows[0].Status != repository.RunInterrupted {
		t.Fatalf("子のステータス = %+v, want interrupted", rows)
	}
	if stopped := f.manager.StopRunning(t.Context()); stopped != 0 {
		t.Fatalf("2 回目の止めた run 数 = %d, want 0", stopped)
	}
}

// TestStopRunningInterruptsOrphanChildRun は実行登録に無い孤立 run と、その子ターンを
// 中断として確定することを確認する（R-SUB-9）。
func TestStopRunningInterruptsOrphanChildRun(t *testing.T) {
	f := newFixture(t)
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD:          f.cwd,
		Provider:     f.parent.Provider(),
		Model:        f.parent.Model(),
		Kind:         repository.KindSubagent,
		ParentID:     f.parent.ID(),
		ParentTurnID: f.turnID,
		Title:        "孤立した子",
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	turn, err := child.StartTurn(t.Context(), transcript.TextContent("子のターン"))
	if err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}
	parentTurnID := f.turnID
	childTurnID := turn.ID
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_orphan", ParentSessionID: f.parent.ID(), ParentTurnID: &parentTurnID,
		ChildSessionID: child.ID(), ChildTurnID: &childTurnID,
		Task: "調査", Provider: "p", Model: "m",
		Status: repository.RunRunning, Async: true,
	}); err != nil {
		t.Fatalf("孤立 run の作成に失敗しました: %v", err)
	}

	if stopped := f.manager.StopRunning(t.Context()); stopped != 1 {
		t.Fatalf("止めた run 数 = %d, want 1", stopped)
	}
	row, err := f.repos.SubagentRuns.Get(t.Context(), "sub_orphan")
	if err != nil {
		t.Fatalf("run の取得に失敗しました: %v", err)
	}
	if row.Status != repository.RunInterrupted || row.EndedAt == nil {
		t.Fatalf("孤立 run = %+v, want interrupted", row)
	}
	if row.NotifiedAt != nil {
		t.Errorf("async の孤立 run の notified_at = %v, want NULL（未通知のまま）", row.NotifiedAt)
	}
	gotTurn, err := f.repos.Turns.Get(t.Context(), turn.ID)
	if err != nil {
		t.Fatalf("子ターンの取得に失敗しました: %v", err)
	}
	if gotTurn.Status != repository.TurnError {
		t.Errorf("子ターンのステータス = %q, want error", gotTurn.Status)
	}
}

// TestAsyncLaunchAfterParentStop は親の停止後に非同期起動を試みても子を作らないことを確認する（R-SUB-9）。
func TestAsyncLaunchAfterParentStop(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	res, err := f.call(ctx, subagent.CallInput{Tasks: []subagent.Input{{Task: "起動しない"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("起動に失敗しました: %v", err)
	}
	if res.Outcomes[0].Status != subagent.StatusInterrupted {
		t.Fatalf("Outcome = %+v, want interrupted", res.Outcomes[0])
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッションが作られています: %+v", children)
	}
	if rows := f.runs(t); len(rows) != 0 {
		t.Fatalf("subagent_runs が作られています: %+v", rows)
	}
}
