package subagent_test

import (
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/subagent"
)

// TestResumeForeground は完了した子への resume が新しいターンを追加することを確認する（T2-02）。
func TestResumeForeground(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "初回結果"}, step{text: "続きの結果"})

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"task":"調べて"}`)
	if out.Failed {
		t.Fatalf("初回実行に失敗しました: %+v", out)
	}
	runs := f.runsList(t)
	if len(runs) != 1 {
		t.Fatalf("runs = %d 件, want 1", len(runs))
	}
	firstID := runs[0].ID
	childID := runs[0].ChildSessionID

	out = f.executeTool(t, tool, `{"action":"resume","id":"`+firstID+`","task":"続きを調べて"}`)
	if out.Failed || !strings.Contains(out.Text, "続きの結果") {
		t.Fatalf("resume = %+v", out)
	}
	// 子セッションは1つのまま、run 行が2件に増える。
	if children := f.childSessions(t); len(children) != 1 || children[0].ID != childID {
		t.Fatalf("子セッション = %+v, want 1 件（%s）", children, childID)
	}
	runs = f.runsList(t)
	if len(runs) != 2 {
		t.Fatalf("resume 後の runs = %d 件, want 2", len(runs))
	}
}

// TestResumeAsync は async の resume が即座に新 run ID を返すことを確認する（T2-02）。
func TestResumeAsync(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "初回"}, step{text: "非同期の続き"})

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"task":"調べて"}`)
	if out.Failed {
		t.Fatalf("初回実行に失敗しました: %+v", out)
	}
	firstID := f.runsList(t)[0].ID

	out = f.executeTool(t, tool, `{"action":"resume","id":"`+firstID+`","task":"続き","async":true}`)
	if out.Failed || !strings.Contains(out.Text, "[subagent] started") {
		t.Fatalf("async resume = %+v", out)
	}
	// 新しい run 行が作られている（ID が異なる）。
	runs := f.runsList(t)
	if len(runs) != 2 {
		t.Fatalf("async resume 後の runs = %d 件, want 2", len(runs))
	}
	// 裏での完了を待つ。child_turn_id は確定時に書かれるため、行が終端するまで待つ。
	deadline := time.Now().Add(10 * time.Second)
	for {
		runs = f.runsList(t)
		done := false
		for _, r := range runs {
			if r.ID != firstID && r.EndedAt != nil {
				done = true
			}
		}
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("async resume が完了しません: %+v", runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestResumeWhileRunning は実行中への resume を拒否することを確認する（D2-4 / T2-03）。
func TestResumeWhileRunning(t *testing.T) {
	f := newFixture(t)
	block := make(chan struct{})
	f.chat.push(step{text: "ブロック中", block: block})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "止まる"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]

	tool := f.newTool()
	out := f.executeTool(t, tool, `{"action":"resume","id":"`+oc.RunID+`","task":"割り込む"}`)
	if !out.Failed || !strings.Contains(out.Text, "is running") {
		t.Fatalf("実行中 resume = %+v, want is running エラー", out)
	}

	close(block)
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}
	// 終了後は recent のステータスが completed になっている。
	rows := f.runsList(t)
	if len(rows) == 0 || rows[0].Status != repository.RunCompleted {
		t.Fatalf("終了後ステータス = %+v", rows)
	}
}
