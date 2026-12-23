package chat_test

import (
	"os"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/testutil"
)

// TestDeleteRequestedSessionTrashedAfterTurn は session_new の delete_current による
// 削除予約が、ターン確定後に trash へ移されることを固定する。
//
// gate で 2 つ目の delta を止めている間は削除されないこと（ターン確定後に行う設計）と、
// 確定後に DB・ディレクトリ・ターン状態のすべてが揃うことを確かめる。
func TestDeleteRequestedSessionTrashedAfterTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "このセッションは消してください")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	// ターン実行中の削除予約（session_new の delete_current 相当）。
	f.service.RequestSessionDelete(sess.ID())

	// gate 解放前（ターン実行中）は削除されない。
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Fatal("ターン確定前に削除されました")
	}

	close(gate)
	waitTurnFinished(t, f, started.Turn.ID)

	trashed := testutil.Eventually(func() bool {
		record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
		if err != nil {
			return false
		}
		return record.DeletedAt != nil
	})
	if !trashed {
		t.Fatal("削除予約したセッションが trash へ移されませんでした")
	}
	if _, err := os.Stat(f.sessions.SessionDir(sess.ID())); !os.IsNotExist(err) {
		t.Fatalf("セッションディレクトリが残っています: %v", err)
	}
	turn, err := f.repos.Turns.Get(t.Context(), started.Turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if turn.Status == repository.TurnRunning {
		t.Fatal("終端確定前に削除され、running が残っています")
	}
}

// TestNoDeleteRequestKeepsSession は削除予約が無い通常のターン終了で
// セッションが消されないことを固定する。終了通知の完了は固定 Sleep ではなく
// OnRunFinish のラッパーで待つ。
func TestNoDeleteRequestKeepsSession(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"応答"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	original := f.service.OnRunFinish()
	finished := make(chan struct{}, 1)
	f.runs.SetOnFinish(func(sessionID string) {
		original(sessionID)
		finished <- struct{}{}
	})

	started, err := f.service.Start(t.Context(), sess.ID(), "通常の依頼")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	waitTurnFinished(t, f, started.Turn.ID)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("ターン終了通知が来ませんでした")
	}

	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Error("削除予約が無いのにセッションが trash へ移されました")
	}
}

// TestDeleteRequestDiscardsFollowupQueue は削除予約がある場合に追記キューが
// 次ターンとして開始されず、削除と一緒に破棄されることを固定する。
func TestDeleteRequestDiscardsFollowupQueue(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "このセッションは消してください")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	f.service.RequestSessionDelete(sess.ID())
	queued, err := f.service.Followup(t.Context(), sess.ID(), "実行されない追記", nil)
	if err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}
	if queued == nil || queued.FollowupID == "" || queued.Turn != nil {
		t.Fatalf("追記の応答 = %+v（待機として積まれるべき）", queued)
	}

	close(gate)
	waitTurnFinished(t, f, started.Turn.ID)

	trashed := testutil.Eventually(func() bool {
		record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
		if err != nil {
			return false
		}
		return record.DeletedAt != nil
	})
	if !trashed {
		t.Fatal("削除予約したセッションが trash へ移されませんでした")
	}
	if items := f.service.Followups(sess.ID()); len(items) != 0 {
		t.Errorf("削除後も追記キューが残っています: %+v", items)
	}
	turns, err := f.service.Turns(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if len(turns) != 1 {
		t.Errorf("ターン数 = %d, want 1（追記の次ターンが開始されては困る）", len(turns))
	}
}

// TestDeleteRequestRetriesAfterChildFinishes は子セッションが実行中のため
// 削除できなかった場合に予約が残り、子の完了後（次の終了通知）に削除されることを固定する。
func TestDeleteRequestRetriesAfterChildFinishes(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"応答"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	// 実行中のターンを持つ子セッションを用意する（親の削除は 409 になる）。
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: sess.ID(),
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	childTurnID := "child-turn-1"
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID:        childTurnID,
		SessionID: child.ID(),
		Seq:       1,
		UserText:  "子の作業",
		Status:    repository.TurnRunning,
		StartedAt: time.Now(),
	}); err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}

	original := f.service.OnRunFinish()
	finished := make(chan struct{}, 2)
	f.runs.SetOnFinish(func(sessionID string) {
		original(sessionID)
		finished <- struct{}{}
	})

	started, err := f.service.Start(t.Context(), sess.ID(), "このセッションは消してください")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	f.service.RequestSessionDelete(sess.ID())
	waitTurnFinished(t, f, started.Turn.ID)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("ターン終了通知が来ませんでした")
	}

	// 子が実行中のため削除は失敗し、予約が残る（セッションは存続）。
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Fatal("子が実行中なのに親セッションが削除されました")
	}

	// 子ターンを確定させ、次の終了通知で再試行すると削除される。
	if err := f.repos.Turns.Finish(t.Context(), childTurnID, repository.TurnFinish{
		Status:  repository.TurnReplied,
		EndedAt: time.Now(),
	}); err != nil {
		t.Fatalf("子ターンの確定に失敗しました: %v", err)
	}
	original(sess.ID())

	trashed := testutil.Eventually(func() bool {
		record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
		if err != nil {
			return false
		}
		return record.DeletedAt != nil
	})
	if !trashed {
		t.Fatal("子の完了後に削除予約が再実行されませんでした")
	}
}
