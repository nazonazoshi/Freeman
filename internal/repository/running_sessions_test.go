package repository_test

import (
	"testing"
	"time"
)

func TestSessionsListByIDs(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "s1", now)
	seedSession(t, repos, "s2", now)
	seedSession(t, repos, "trashed", now)
	if err := repos.Sessions.Trash(ctx, "trashed", now); err != nil {
		t.Fatalf("セッションの削除に失敗しました: %v", err)
	}

	got, err := repos.Sessions.ListByIDs(ctx, []string{"s2", "missing", "s1", "trashed"})
	if err != nil {
		t.Fatalf("ListByIDs が失敗しました: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListByIDs = %d 件, want 2: %+v", len(got), got)
	}
	ids := map[string]bool{}
	for _, session := range got {
		ids[session.ID] = true
	}
	if !ids["s1"] || !ids["s2"] || ids["missing"] || ids["trashed"] {
		t.Fatalf("ListByIDs の ID = %v, want s1/s2 のみ", ids)
	}

	empty, err := repos.Sessions.ListByIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空の ListByIDs = %+v, %v, want 空・nil", empty, err)
	}
}
