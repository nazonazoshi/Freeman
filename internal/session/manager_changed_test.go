package session_test

import (
	"testing"

	"freeman/internal/session"
)

// TestOnChangedNotifiesRenameAndTrash は改名と削除で ChangedInfo が届くことを固定する。
// 作成通知（SetOnCreated）とは別口に、トップページの一覧更新用に使う。
func TestOnChangedNotifiesRenameAndTrash(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	var got []session.ChangedInfo
	f.manager.SetOnChanged(func(info session.ChangedInfo) {
		got = append(got, info)
	})

	first := f.createSessionAt(t.TempDir())
	second := f.createSessionAt(t.TempDir())

	if _, err := f.manager.Rename(ctx, first.ID(), "改名タイトル"); err != nil {
		t.Fatalf("Rename が失敗しました: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("通知数 = %d, want 1: %+v", len(got), got)
	}
	if got[0].SessionID != first.ID() || got[0].Change != session.ChangedRenamed {
		t.Fatalf("got[0] = %+v, want session=%s change=%s", got[0], first.ID(), session.ChangedRenamed)
	}
	if got[0].Kind != "root" {
		t.Fatalf("got[0].Kind = %q, want root", got[0].Kind)
	}

	if _, err := f.manager.Trash(ctx, second.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("通知数 = %d, want 2: %+v", len(got), got)
	}
	if got[1].SessionID != second.ID() || got[1].Change != session.ChangedDeleted {
		t.Fatalf("got[1] = %+v, want session=%s change=%s", got[1], second.ID(), session.ChangedDeleted)
	}

	// 失敗した改名・削除では通知しない。
	if _, err := f.manager.Rename(ctx, second.ID(), "x"); err == nil {
		t.Fatal("削除済みセッションの改名が成功してしまいました")
	}
	if len(got) != 2 {
		t.Fatalf("失敗時の通知数 = %d, want 2", len(got))
	}
}
