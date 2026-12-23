package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
)

// TestTrashSessionsByCWDDeletesOnlyTargetGroup は cwd が一致する通常セッションだけを
// trash へ移し、他の cwd のセッションを残すことを固定する。
func TestTrashSessionsByCWDDeletesOnlyTargetGroup(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	otherCWD := t.TempDir()
	target := []string{}
	for range 2 {
		created, err := f.sessions.Create(t.Context(), session.CreateInput{
			CWD: f.cwd, Provider: "fake", Model: "model-a", Title: "対象",
		})
		if err != nil {
			t.Fatalf("セッションの作成に失敗しました: %v", err)
		}
		target = append(target, created.ID())
	}
	other, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: otherCWD, Provider: "fake", Model: "model-a", Title: "別グループ",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	repos := f.repos
	now := time.Now()
	noCWDID := "no-cwd-session"
	if err := repos.Sessions.Create(t.Context(), repository.Session{
		ID: noCWDID, CWD: "", Provider: "fake", Model: "model-a",
		Kind: repository.KindRoot, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("cwd なしセッションの作成に失敗しました: %v", err)
	}

	if err := f.service.TrashSessionsByCWD(t.Context(), f.cwd); err != nil {
		t.Fatalf("TrashSessionsByCWD が失敗しました: %v", err)
	}
	for _, id := range target {
		record, err := f.repos.Sessions.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt == nil {
			t.Errorf("セッション %s が削除されていません", id)
		}
	}
	for _, id := range []string{other.ID(), noCWDID} {
		record, err := f.repos.Sessions.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt != nil {
			t.Errorf("対象外のセッション %s が削除されました", id)
		}
	}

	// 空 cwd のまとまりも削除できる。
	if err := f.service.TrashSessionsByCWD(t.Context(), ""); err != nil {
		t.Fatalf("空 cwd の TrashSessionsByCWD が失敗しました: %v", err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), noCWDID)
	if err != nil {
		t.Fatalf("セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt == nil {
		t.Error("空 cwd のセッションが削除されていません")
	}
}

// TestTrashSessionsByCWDRejectsRunningWithoutPartialDelete はグループ内に実行中の
// セッションがある場合、何も削除せず ErrSessionBusy で拒否することを固定する。
func TestTrashSessionsByCWDRejectsRunningWithoutPartialDelete(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")

	running := f.createSession("model-a")
	idle := f.createSession("model-a")
	if _, err := f.service.Start(t.Context(), running.ID(), "削除テスト"); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := f.service.TrashSessionsByCWD(ctx, f.cwd); !errors.Is(err, run.ErrSessionBusy) {
		t.Fatalf("実行中を含むグループのエラー = %v, want ErrSessionBusy", err)
	}
	for _, id := range []string{running.ID(), idle.ID()} {
		record, err := f.repos.Sessions.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt != nil {
			t.Errorf("拒否されたのにセッション %s が削除されました", id)
		}
	}
}
