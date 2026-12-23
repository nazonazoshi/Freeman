package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/web/chat"
)

func (f *runningFixture) createRunningSession(t *testing.T, title string) *session.Session {
	t.Helper()
	created, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "model-a", Title: title,
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created
}

func (f *runningFixture) connectRunningSessions(t *testing.T, viewerID string) (*http.Response, context.CancelFunc, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		f.server.URL+"/sessions/"+viewerID+"/running-sessions/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("SSE の接続に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	return resp, cancel, bufio.NewReader(resp.Body)
}

func TestRunningSessionsJSON(t *testing.T) {
	f := newRunningFixture(t)
	viewer := f.createRunningSession(t, "閲覧中")
	other := f.createRunningSession(t, "別セッション")
	gate := make(chan struct{})
	defer close(gate)
	f.startBlockingTurn(t, "turn-viewer", viewer.ID(), gate)
	f.startBlockingTurnOn(t, f.subagentRuns, "turn-other", other.ID(), gate)

	resp, err := http.Get(f.server.URL + "/sessions/" + viewer.ID() + "/running-sessions")
	if err != nil {
		t.Fatalf("JSON の取得に失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", resp.StatusCode)
	}
	var view chat.RunningSessionsView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("JSON のデコードに失敗しました: %v", err)
	}
	if len(view.Sessions) != 1 || view.Sessions[0].SessionID != other.ID() || view.Sessions[0].Title != "別セッション" {
		t.Fatalf("view = %+v, want 別セッション1件", view)
	}
}

func TestRunningSessionsEventsSnapshotAndChanged(t *testing.T) {
	f := newRunningFixture(t)
	viewer := f.createRunningSession(t, "閲覧中")
	other := f.createRunningSession(t, "別セッション")
	gate := make(chan struct{})
	f.startBlockingTurn(t, "turn-other", other.ID(), gate)

	resp, cancel, reader := f.connectRunningSessions(t, viewer.ID())
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	name, data := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want snapshot", name)
	}
	var snapshot chat.RunningSessionsView
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v", err)
	}
	if len(snapshot.Sessions) != 1 || snapshot.Sessions[0].SessionID != other.ID() {
		t.Fatalf("snapshot = %+v, want 別セッション1件", snapshot)
	}

	close(gate)
	name, _ = readSSEEvent(t, reader)
	if name != chat.RunningSessionsChangedEvent {
		t.Fatalf("終了時イベント = %q, want changed", name)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

func TestRunningSessionsEventsStartedAndChildManager(t *testing.T) {
	f := newRunningFixture(t)
	viewer := f.createRunningSession(t, "閲覧中")
	other := f.createRunningSession(t, "別セッション")
	childParent := f.createRunningSession(t, "別の親")
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: childParent.ID(), Title: "subagent: 調査",
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	resp, cancel, reader := f.connectRunningSessions(t, viewer.ID())
	name, _ := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want snapshot", name)
	}

	rootGate := make(chan struct{})
	f.startBlockingTurn(t, "turn-root", other.ID(), rootGate)
	name, _ = readSSEEvent(t, reader)
	if name != chat.RunningSessionsChangedEvent {
		t.Fatalf("親 Manager の開始時イベント = %q, want changed", name)
	}

	childGate := make(chan struct{})
	f.startBlockingTurnOn(t, f.subagentRuns, "turn-child", child.ID(), childGate)
	name, data := readSSEEvent(t, reader)
	if name != chat.RunningSessionsChangedEvent {
		t.Fatalf("子 Manager の開始時イベント = %q, want changed: %s", name, data)
	}
	view, err := f.service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	// ソートは StartedAt → SessionID 昇順で、同一秒なら SessionID 生成のランダム成分に依存するため
	// 順序固定せず、ルートと子が含まれることを検証する。
	if len(view.Sessions) != 2 {
		t.Fatalf("子 Manager 開始後の view = %+v, want ルートと子の2件", view)
	}
	var hasRoot, hasChild bool
	for _, row := range view.Sessions {
		if row.SessionID == other.ID() {
			hasRoot = row.Title == "別セッション" && row.Kind == "root"
		}
		if row.SessionID == child.ID() {
			hasChild = row.Title == "調査" && row.Kind == "subagent"
		}
	}
	if !hasRoot || !hasChild {
		t.Fatalf("子 Manager 開始後の view = %+v, want ルートと子", view)
	}

	close(rootGate)
	close(childGate)
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

func TestRunningSubscriptionContextCancelReleasesBothManagers(t *testing.T) {
	f := newRunningFixture(t)
	viewer := f.createRunningSession(t, "閲覧中")
	ctx, cancel := context.WithCancel(t.Context())
	sub := f.service.SubscribeRunningSessions(ctx, viewer.ID())
	defer sub.Cancel()
	if f.runs.ActiveSubscriberCount() != 1 || f.subagentRuns.ActiveSubscriberCount() != 1 {
		t.Fatalf("購読開始後の購読者数 = parent:%d child:%d, want 両方1",
			f.runs.ActiveSubscriberCount(), f.subagentRuns.ActiveSubscriberCount())
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.runs.ActiveSubscriberCount() == 0 && f.subagentRuns.ActiveSubscriberCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("ctx キャンセル後も購読者が残っています: parent=%d child=%d",
		f.runs.ActiveSubscriberCount(), f.subagentRuns.ActiveSubscriberCount())
}

func TestRunningSessionsEventsDisconnectCancelsBothManagers(t *testing.T) {
	f := newRunningFixture(t)
	viewer := f.createRunningSession(t, "閲覧中")
	resp, cancel, reader := f.connectRunningSessions(t, viewer.ID())
	name, _ := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want snapshot", name)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}
