package subagent_test

import (
	"context"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/subagent"
	"freeman/internal/tool"
)

// TestAsyncReturnsIDAndCompletesInBackground は async が即座に ID を返し、
// 裏で完了して DB に async=1 と notified_at=NULL で確定することを確認する（A71 / T2 系）。
func TestAsyncReturnsIDAndCompletesInBackground(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "調査結果です"})

	result, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}
	if len(result.Outcomes) != 1 {
		t.Fatalf("Outcomes = %d 件, want 1", len(result.Outcomes))
	}
	oc := result.Outcomes[0]
	if oc.RunID == "" || oc.Status != subagent.StatusRunningAsync || !oc.Async {
		t.Fatalf("受付 Outcome = %+v", oc)
	}
	// 即完了台本では登録直後に完了しうるため、ActiveCount の有無は競合する。
	// 登録されたことは ChildTurnID の有無と DB 行の存在で確認する。

	// 裏での完了を待つ（WaitTurn は子ターン ID で待てる）。
	childTurnID := oc.ChildTurnID
	if err := f.runMgr.WaitTurn(t.Context(), childTurnID); err != nil {
		t.Fatalf("子ターンの終端待ちに失敗しました: %v", err)
	}

	runs := f.runsList(t)
	if len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}
	row := runs[0]
	if !row.Async {
		t.Error("async 列が立っていません")
	}
	if row.Status != repository.RunCompleted {
		t.Errorf("status = %q, want completed", row.Status)
	}
	if row.NotifiedAt != nil {
		t.Errorf("notified_at = %v, want NULL（通知は次ターン）", row.NotifiedAt)
	}
	if row.EndedAt == nil {
		t.Error("ended_at が入っていません")
	}
}

// TestAsyncRunRowStoresChildTurnID は running 行に子ターン ID が保存され、
// 停止・中断時に子ターンを特定できることを確認する（R-SUB-9）。
func TestAsyncRunRowStoresChildTurnID(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "待機中", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]
	rows := f.runsList(t)
	if len(rows) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(rows))
	}
	if rows[0].ChildTurnID == nil || *rows[0].ChildTurnID != oc.ChildTurnID {
		t.Fatalf("running 行の child_turn_id = %v, want %q", rows[0].ChildTurnID, oc.ChildTurnID)
	}
	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
}

// TestAsyncPlusTasksRejected は async + tasks を即時エラーにし、子を作らないことを確認する（D2-2 / T2-01）。
func TestAsyncPlusTasksRejected(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "使われない"})

	tool := f.newTool()
	outcome, err := tool.Execute(context.Background(), []byte(`{"tasks":[{"task":"a"},{"task":"b"}],"async":true}`),
		f.execContext())
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed {
		t.Fatalf("async+tasks が成功扱いです: %+v", outcome)
	}
	if len(f.childSessions(t)) != 0 {
		t.Error("子セッションが作られています")
	}
	if len(f.runsList(t)) != 0 {
		t.Error("subagent_runs が作られています")
	}
}

// TestAsyncLimit は枠が無いときに ERROR を返し、親を止めないことを確認する（A74 / A76）。
func TestAsyncLimit(t *testing.T) {
	f := newFixture(t)
	// max_concurrent=1 の Manager を作り、1件目をブロック台本で占有する。
	block := make(chan struct{})
	f.chat.push(step{text: "ブロック中", block: block}, step{text: "2件目"})
	f.manager = f.newManagerWith(subagent.Options{
		Startup: subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 1},
	})

	res1, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "1件目"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("1件目の起動に失敗しました: %v", err)
	}
	childTurnID := res1.Outcomes[0].ChildTurnID

	// 2件目は即時エラー（枠なし）。子セッションは増えない。
	before := len(f.childSessions(t))
	_, err = f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "2件目"}}, Async: true}, nil)
	if err == nil {
		t.Fatal("枠なしで async 起動が成功しています")
	}
	if len(f.childSessions(t)) != before {
		t.Errorf("枠なし起動で子セッションが増えました: %d -> %d", before, len(f.childSessions(t)))
	}

	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), childTurnID); err != nil {
		t.Fatalf("1件目の終端待ちに失敗しました: %v", err)
	}
}

// runsList は fixture の runs ヘルパー（ListByParent）の別名。
func (f *fixture) runsList(t *testing.T) []repository.Run {
	t.Helper()
	return f.runs(t)
}

// execContext は Execute 用の ExecContext を返す。
func (f *fixture) execContext() tool.ExecContext {
	return tool.ExecContext{CWD: f.cwd, SessionDir: f.parent.Dir(), TurnID: f.turnID}
}
