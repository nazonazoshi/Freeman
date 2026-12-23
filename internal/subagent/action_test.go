package subagent_test

import (
	"strings"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/subagent"
)

// TestStatusWaitOutput は async 完了後の status/wait/output を確認する（A71〜A73）。
func TestStatusWaitOutput(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "調査結果です"})

	// async で起動して完了を待つ。
	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"action":"status","id":"`+oc.RunID+`"}`)
	if out.Failed || !strings.Contains(out.Text, oc.RunID) || !strings.Contains(out.Text, "completed") {
		t.Fatalf("status（単件）= %+v", out)
	}
	out = f.executeTool(t, tool, `{"action":"status"}`)
	if out.Failed || !strings.Contains(out.Text, oc.RunID) {
		t.Fatalf("status（一覧）= %+v", out)
	}
	out = f.executeTool(t, tool, `{"action":"wait","id":"`+oc.RunID+`","timeout_ms":1000}`)
	if out.Failed || !strings.Contains(out.Text, "調査結果です") {
		t.Fatalf("wait = %+v", out)
	}
	out = f.executeTool(t, tool, `{"action":"output","id":"`+oc.RunID+`"}`)
	if out.Failed || !strings.Contains(out.Text, "調査結果です") {
		t.Fatalf("output = %+v", out)
	}
	// 未知 ID はエラー。
	out = f.executeTool(t, tool, `{"action":"status","id":"sub_unknown0"}`)
	if !out.Failed || !strings.Contains(out.Text, "not found") {
		t.Fatalf("未知 ID の status = %+v", out)
	}
}

// TestWaitTimeout は wait のタイムアウトが running を成功扱いで返すことを確認する（D2-3 / T2-08）。
func TestWaitTimeout(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "ブロック", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "待つ"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"action":"wait","id":"`+oc.RunID+`","timeout_ms":200}`)
	if out.Failed || !strings.Contains(out.Text, "running") || !strings.Contains(out.Text, "window elapsed") {
		t.Fatalf("wait タイムアウト = %+v", out)
	}
	out = f.executeTool(t, tool, `{"action":"output","id":"`+oc.RunID+`"}`)
	if !out.Failed {
		t.Fatalf("running 中の output が成功しています: %+v", out)
	}

	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
}

// TestStopIdempotent は stop が即時 stopping を返し、2 回目はステータスを返すことを確認する（D2-11 / T2-10）。
func TestStopIdempotent(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "長引く", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "止める"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"action":"stop","id":"`+oc.RunID+`"}`)
	if out.Failed || !strings.Contains(out.Text, "stopping") {
		t.Fatalf("stop（1 回目）= %+v", out)
	}
	// 子の ctx がキャンセルされるため、ブロックは解除される（scriptedChat は block を見ないため、
	// 走行中のモデル呼び出しが返るまで待つ。ここでは終端を待ってから 2 回目を確認する）。
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
	out = f.executeTool(t, tool, `{"action":"stop","id":"`+oc.RunID+`"}`)
	if out.Failed {
		t.Fatalf("stop（2 回目）がエラーです: %+v", out)
	}

	// 最終ステータスは interrupted になっている。
	rows := f.runsList(t)
	if len(rows) == 0 || rows[0].Status != repository.RunInterrupted {
		t.Fatalf("stop 後のステータス = %+v", rows)
	}
}

// TestActionExclusivity は排他違反が即時エラーになることを確認する。
func TestActionExclusivity(t *testing.T) {
	f := newFixture(t)
	tool := f.newTool()
	for _, arguments := range []string{
		`{"action":"wait","timeout_ms":100}`,                 // id なし
		`{"action":"wait","id":"sub_x","timeout_ms":0}`,      // 範囲外
		`{"action":"wait","id":"sub_x","timeout_ms":600001}`, // 範囲外
		`{"action":"status","id":"sub_x","task":"余分"}`,       // status に task
		`{"action":"bogus","id":"sub_x"}`,                    // 未知 action
		`{"action":"stop"}`,                                  // id なし
		`{"action":"resume","id":"sub_x"}`,                   // task なし
	} {
		result := f.executeTool(t, tool, arguments)
		if !result.Failed {
			t.Fatalf("%s が成功しています: %+v", arguments, result)
		}
	}
}
