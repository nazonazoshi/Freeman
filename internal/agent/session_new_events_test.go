package agent_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"freeman/internal/tool"
)

// fakeSessionNewTool は session_new の結果を模す偽ツール。
// 実装は agent が session_new の機械可読行から通知を拾う経路だけを確かめる。
type fakeSessionNewTool struct {
	text   string
	failed bool
}

func (f fakeSessionNewTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        "session_new",
		Description: "Create a new session (test stub).",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (f fakeSessionNewTool) Execute(context.Context, json.RawMessage, tool.ExecContext) (tool.Outcome, error) {
	return tool.Outcome{Text: f.text, Failed: f.failed}, nil
}

// TestSessionNewDeleteEventsThroughInvoke は session_new の結果に含まれる
// [session_created] と [session_delete_requested] を agent が拾い、
// 作成通知 → 削除予約の順でイベントを出すことを固定する。
// tool_invoke 経由（result.Target が session_new になる経路）で確認する。
func TestSessionNewDeleteEventsThroughInvoke(t *testing.T) {
	f := newFixture(t)
	const newID = "new-session-1"
	text := "新しいセッションを作成しました: " + newID +
		"\n[session_created] session_id=" + newID + " mode=create" +
		"\n現在のセッションを削除予約しました。\n[session_delete_requested] session_id=" + f.session.ID()

	f.toolStep("作成します", invokeCall("call_1", "session_new", `{}`))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(fakeSessionNewTool{text: text})
	f.runTurn(t.Context(), a, "このセッションは消して新しいセッションで作業して")

	if got := f.events.Created(); !slices.Equal(got, []string{newID}) {
		t.Errorf("OnSessionCreated = %v, want [%s]", got, newID)
	}
	if got := f.events.Deleted(); !slices.Equal(got, []string{f.session.ID()}) {
		t.Errorf("OnSessionDeleteRequested = %v, want [%s]", got, f.session.ID())
	}
	wantOrder := []string{"created:" + newID, "delete:" + f.session.ID()}
	if got := f.events.Order(); !slices.Equal(got, wantOrder) {
		t.Errorf("通知順 = %v, want %v", got, wantOrder)
	}
}

// TestSessionNewDeleteEventOnFailedToolResult は run の開始失敗などで
// ツール結果が失敗でも、マーカーがあれば両方の通知がされることを固定する。
func TestSessionNewDeleteEventOnFailedToolResult(t *testing.T) {
	f := newFixture(t)
	const newID = "new-session-2"
	text := "ERROR: session_new: セッション " + newID +
		" は作成しましたが、タスクを開始できませんでした" +
		"\n[session_created] session_id=" + newID + " mode=run" +
		"\n現在のセッションを削除予約しました。\n[session_delete_requested] session_id=" + f.session.ID()

	f.toolStep("実行します", invokeCall("call_1", "session_new", `{}`))
	f.textStep("失敗しました")

	a := f.newAgentWithExtraTools(fakeSessionNewTool{text: text, failed: true})
	f.runTurn(t.Context(), a, "消して実行して")

	if got := f.events.Created(); !slices.Equal(got, []string{newID}) {
		t.Errorf("OnSessionCreated = %v, want [%s]", got, newID)
	}
	if got := f.events.Deleted(); !slices.Equal(got, []string{f.session.ID()}) {
		t.Errorf("OnSessionDeleteRequested = %v, want [%s]", got, f.session.ID())
	}
}

// TestSessionNewNoDeleteMarkerNoEvent は削除予約のマーカーが無い結果で
// OnSessionDeleteRequested が呼ばれないことを固定する。
func TestSessionNewNoDeleteMarkerNoEvent(t *testing.T) {
	f := newFixture(t)
	const newID = "new-session-3"
	text := "[session_created] session_id=" + newID + " mode=create"

	f.toolStep("作成します", invokeCall("call_1", "session_new", `{}`))
	f.textStep("完了しました")

	a := f.newAgentWithExtraTools(fakeSessionNewTool{text: text})
	f.runTurn(t.Context(), a, "新しいセッションを作って")

	if got := f.events.Created(); !slices.Equal(got, []string{newID}) {
		t.Errorf("OnSessionCreated = %v, want [%s]", got, newID)
	}
	if got := f.events.Deleted(); len(got) != 0 {
		t.Errorf("OnSessionDeleteRequested = %v, want なし", got)
	}
}
