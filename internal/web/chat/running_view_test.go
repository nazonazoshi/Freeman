package chat_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/web/chat"
)

// startRunningViewTurn は一覧テスト用に指定時刻の実行中ターンを登録する。
func startRunningViewTurn(t *testing.T, manager *run.Manager, sessionID, turnID string, startedAt time.Time, gate <-chan struct{}) {
	t.Helper()
	if err := manager.Start(run.StartInput{
		TurnID: turnID, SessionID: sessionID,
		Meta: run.Meta{TurnID: turnID, StartedAt: startedAt},
		Turn: run.TurnState{ID: turnID, Seq: 1, Status: run.StatusRunning},
		Exec: func(ctx context.Context, _ *run.Emitter) run.Outcome {
			select {
			case <-gate:
				return run.Outcome{Status: "replied"}
			case <-ctx.Done():
				return run.Outcome{Status: "error", Error: "中断しました"}
			}
		},
	}); err != nil {
		t.Fatalf("実行中ターンの開始に失敗しました: %v", err)
	}
}

func newRunningViewChildManager(t *testing.T) *run.Manager {
	t.Helper()
	manager := run.New(run.Options{Base: context.Background(), MaxConcurrent: 8, Heartbeat: time.Hour, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Finalize(ctx)
	})
	return manager
}

func createRunningViewChild(t *testing.T, f *fixture, parentID, title string) *session.Session {
	t.Helper()
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Kind: "subagent", ParentID: parentID, Title: title,
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	return child
}

func runningViewService(t *testing.T, f *fixture, children *run.Manager) *chat.Service {
	t.Helper()
	service, err := chat.New(chat.Options{
		Config: f.cfg, Sessions: f.sessions, Repos: f.repos, Models: f.models,
		Runs: f.runs, SubagentRuns: children, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("Service の作成に失敗しました: %v", err)
	}
	return service
}

func TestRunningSessionsRootViewerExcludesFamily(t *testing.T) {
	f := newFixture(t, 8)
	f.useProvider("http://127.0.0.1:1", "", "")
	viewer := f.createSession("model-a")
	ownChild := createRunningViewChild(t, f, viewer.ID(), "自分の子")
	other := f.createSession("model-a")
	otherParent := f.createSession("model-a")
	otherChild := createRunningViewChild(t, f, otherParent.ID(), "subagent: 他人の調査")
	children := newRunningViewChildManager(t)
	service := runningViewService(t, f, children)
	gate := make(chan struct{})
	defer close(gate)
	now := time.Now()
	startRunningViewTurn(t, f.runs, viewer.ID(), "turn-viewer", now, gate)
	startRunningViewTurn(t, children, ownChild.ID(), "turn-own-child", now, gate)
	startRunningViewTurn(t, f.runs, other.ID(), "turn-other", now.Add(time.Second), gate)
	startRunningViewTurn(t, children, otherChild.ID(), "turn-other-child", now.Add(2*time.Second), gate)

	view, err := service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 2 {
		t.Fatalf("Sessions = %+v, want 他人のルートと子", view.Sessions)
	}
	if view.Sessions[0].SessionID != other.ID() || view.Sessions[0].Kind != "root" {
		t.Errorf("1行目 = %+v, want 他人のルート", view.Sessions[0])
	}
	if view.Sessions[1].SessionID != otherChild.ID() || view.Sessions[1].Kind != "subagent" || view.Sessions[1].Title != "他人の調査" {
		t.Errorf("2行目 = %+v, want サブエージェント・接頭辞なし", view.Sessions[1])
	}
	if view.Sessions[1].Provider != "fake" || view.Sessions[1].Model != "model-a" || view.Sessions[1].TurnID != "turn-other-child" {
		t.Errorf("2行目の詳細 = %+v", view.Sessions[1])
	}
}

func TestRunningSessionsChildViewerExcludesParentAndSiblings(t *testing.T) {
	f := newFixture(t, 8)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	viewer := createRunningViewChild(t, f, parent.ID(), "閲覧の子")
	sibling := createRunningViewChild(t, f, parent.ID(), "兄弟")
	other := f.createSession("model-a")
	otherParent := f.createSession("model-a")
	otherChild := createRunningViewChild(t, f, otherParent.ID(), "別家族の子")
	children := newRunningViewChildManager(t)
	service := runningViewService(t, f, children)
	gate := make(chan struct{})
	defer close(gate)
	now := time.Now()
	startRunningViewTurn(t, f.runs, parent.ID(), "turn-parent", now, gate)
	startRunningViewTurn(t, children, viewer.ID(), "turn-viewer", now, gate)
	startRunningViewTurn(t, children, sibling.ID(), "turn-sibling", now, gate)
	startRunningViewTurn(t, f.runs, other.ID(), "turn-other", now, gate)
	startRunningViewTurn(t, children, otherChild.ID(), "turn-other-child", now, gate)

	view, err := service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 2 {
		t.Fatalf("Sessions = %+v, want 無関係なルートと子", view.Sessions)
	}
	wantFirst, wantSecond := other.ID(), otherChild.ID()
	if wantFirst > wantSecond {
		wantFirst, wantSecond = wantSecond, wantFirst
	}
	if view.Sessions[0].SessionID != wantFirst || view.Sessions[1].SessionID != wantSecond {
		t.Fatalf("Sessions = %+v, want 同時刻は ID 順 (%s, %s)", view.Sessions, wantFirst, wantSecond)
	}
}

func TestRunningSessionsOrderingAndTitles(t *testing.T) {
	f := newFixture(t, 8)
	f.useProvider("http://127.0.0.1:1", "", "")
	viewer := f.createSession("model-a")
	first := f.createSession("model-a")
	second := f.createSession("model-a")
	untitled := f.createSession("model-a")
	longTitle := f.createSession("model-a")
	if err := f.repos.Sessions.Rename(t.Context(), longTitle.ID(), strings.Repeat("あ", 21), time.Now()); err != nil {
		t.Fatalf("タイトルの設定に失敗しました: %v", err)
	}
	children := newRunningViewChildManager(t)
	service := runningViewService(t, f, children)
	gate := make(chan struct{})
	defer close(gate)
	base := time.Now()
	// 同時刻は session_id 順、全体は started_at 昇順。
	startRunningViewTurn(t, f.runs, second.ID(), "turn-second", base, gate)
	startRunningViewTurn(t, f.runs, first.ID(), "turn-first", base, gate)
	startRunningViewTurn(t, f.runs, untitled.ID(), "turn-untitled", base.Add(-time.Second), gate)
	startRunningViewTurn(t, children, longTitle.ID(), "turn-long", base.Add(time.Second), gate)

	view, err := service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 4 {
		t.Fatalf("Sessions = %+v, want 4件", view.Sessions)
	}
	wantIDs := []string{untitled.ID(), first.ID(), second.ID(), longTitle.ID()}
	if first.ID() > second.ID() {
		wantIDs[1], wantIDs[2] = wantIDs[2], wantIDs[1]
	}
	for i, want := range wantIDs {
		if view.Sessions[i].SessionID != want {
			t.Errorf("%d行目の ID = %q, want %q", i, view.Sessions[i].SessionID, want)
		}
	}
	if view.Sessions[0].Title != "(無題)" {
		t.Errorf("空タイトル = %q, want (無題)", view.Sessions[0].Title)
	}
	if got, want := view.Sessions[3].Title, strings.Repeat("あ", 20)+"…"; got != want {
		t.Errorf("長いタイトル = %q, want %q", got, want)
	}
}

func TestRunningSessionsSubagentPrefixOnlyTitleFallsBack(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	viewer := f.createSession("model-a")
	otherParent := f.createSession("model-a")
	child := createRunningViewChild(t, f, otherParent.ID(), "仮タイトル")
	if err := f.repos.Sessions.Rename(t.Context(), child.ID(), "subagent: ", time.Now()); err != nil {
		t.Fatalf("接頭辞だけのタイトルの設定に失敗しました: %v", err)
	}
	children := newRunningViewChildManager(t)
	service := runningViewService(t, f, children)
	gate := make(chan struct{})
	defer close(gate)
	startRunningViewTurn(t, children, child.ID(), "turn-child", time.Now(), gate)

	view, err := service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 1 || view.Sessions[0].Title != "(無題)" {
		t.Fatalf("Sessions = %+v, want 接頭辞除去後も(無題)", view.Sessions)
	}
}

func TestRunningSessionsDropsMissingAndTrashed(t *testing.T) {
	f := newFixture(t, 8)
	f.useProvider("http://127.0.0.1:1", "", "")
	viewer := f.createSession("model-a")
	trashed := f.createSession("model-a")
	children := newRunningViewChildManager(t)
	service := runningViewService(t, f, children)
	gate := make(chan struct{})
	defer close(gate)
	startRunningViewTurn(t, f.runs, "missing-session", "turn-missing", time.Now(), gate)
	startRunningViewTurn(t, children, trashed.ID(), "turn-trashed", time.Now(), gate)
	if err := f.repos.Sessions.Trash(t.Context(), trashed.ID(), time.Now()); err != nil {
		t.Fatalf("セッションの削除に失敗しました: %v", err)
	}

	view, err := service.RunningSessions(t.Context(), viewer.ID())
	if err != nil {
		t.Fatalf("RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 0 || view.Sessions == nil {
		t.Fatalf("Sessions = %+v, want 空配列", view.Sessions)
	}

	// 閲覧者自体が存在しない場合もエラーにせず、他人分を返す。
	other := f.createSession("model-a")
	startRunningViewTurn(t, f.runs, other.ID(), "turn-other", time.Now(), gate)
	view, err = service.RunningSessions(t.Context(), "missing-viewer")
	if err != nil {
		t.Fatalf("不存在の閲覧者で RunningSessions が失敗しました: %v", err)
	}
	if len(view.Sessions) != 1 || view.Sessions[0].SessionID != other.ID() {
		t.Fatalf("不存在の閲覧者の Sessions = %+v, want 他人1件", view.Sessions)
	}
}
