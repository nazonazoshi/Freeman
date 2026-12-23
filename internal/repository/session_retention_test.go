package repository_test

import (
	"testing"
	"time"

	"freeman/internal/repository"
)

// seedRetentionSession は保持・復元テスト用のセッションを 1 行入れる。
func seedRetentionSession(t *testing.T, repos *repository.Repos, in repository.Session) {
	t.Helper()
	if in.CreatedAt.IsZero() {
		in.CreatedAt = in.UpdatedAt
	}
	if err := repos.Sessions.Create(t.Context(), in); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
}

// TestRestoreTree は deleted_at が消え、ルートの updated_at だけ now になることを確認する（計画書 §5.2）。
func TestRestoreTree(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	deletedAt := base.Add(time.Hour)
	parentID := "root-1"

	seedRetentionSession(t, repos, repository.Session{
		ID: "root-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &deletedAt,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "child-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: &parentID,
		CreatedAt: base, UpdatedAt: base.Add(30 * time.Minute), DeletedAt: &deletedAt,
	})

	now := base.Add(2 * time.Hour)
	if err := repos.Sessions.RestoreTree(ctx, []string{"root-1", "child-1"}, "root-1", now); err != nil {
		t.Fatalf("RestoreTree が失敗しました: %v", err)
	}

	root, err := repos.Sessions.Get(ctx, "root-1")
	if err != nil {
		t.Fatalf("ルートの取得に失敗しました: %v", err)
	}
	if root.DeletedAt != nil {
		t.Errorf("ルートの deleted_at = %v, want nil", root.DeletedAt)
	}
	if !root.UpdatedAt.Equal(now) {
		t.Errorf("ルートの updated_at = %v, want %v", root.UpdatedAt, now)
	}

	child, err := repos.Sessions.Get(ctx, "child-1")
	if err != nil {
		t.Fatalf("子の取得に失敗しました: %v", err)
	}
	if child.DeletedAt != nil {
		t.Errorf("子の deleted_at = %v, want nil", child.DeletedAt)
	}
	if !child.UpdatedAt.Equal(base.Add(30 * time.Minute)) {
		t.Errorf("子の updated_at = %v, want 据え置き", child.UpdatedAt)
	}

	// 対象が空なら何もしない。
	if err := repos.Sessions.RestoreTree(ctx, nil, "root-1", now); err != nil {
		t.Errorf("空の対象の RestoreTree が失敗しました: %v", err)
	}
}

// TestListTrashedRoots は子・一時セッションを含まず deleted_at 降順であることを確認する（計画書 §5.3）。
func TestListTrashedRoots(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	newDeleted := base.Add(2 * time.Hour)
	newestDeleted := base.Add(3 * time.Hour)

	seedRetentionSession(t, repos, repository.Session{
		ID: "trash-old", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "trash-new-a", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &newDeleted,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "trash-new-b", CWD: "/work/b", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &newDeleted,
	})
	// 子セッションはゴミ箱一覧に含めない（削除日時が一番新しくても出すぎるため）。
	parentID := "trash-old"
	seedRetentionSession(t, repos, repository.Session{
		ID: "trash-child", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: &parentID,
		CreatedAt: base, UpdatedAt: base, DeletedAt: &newestDeleted,
	})
	// 一時セッションはゴミ箱一覧に含めない。
	seedRetentionSession(t, repos, repository.Session{
		ID: "trash-ephemeral", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Ephemeral: true, CreatedAt: base, UpdatedAt: base, DeletedAt: &newestDeleted,
	})
	// 保持中のセッションはゴミ箱一覧に含めない。
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-root", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})

	roots, err := repos.Sessions.ListTrashedRoots(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListTrashedRoots が失敗しました: %v", err)
	}
	// deleted_at 降順（同点は id 降順）。
	want := []string{"trash-new-b", "trash-new-a", "trash-old"}
	if len(roots) != len(want) {
		t.Fatalf("ゴミ箱のルート = %+v, want %v", roots, want)
	}
	for i, id := range want {
		if roots[i].ID != id {
			t.Errorf("ゴミ箱の %d 件目 = %q, want %q", i, roots[i].ID, id)
		}
	}

	count, err := repos.Sessions.CountTrashedRoots(ctx)
	if err != nil {
		t.Fatalf("CountTrashedRoots が失敗しました: %v", err)
	}
	if count != len(want) {
		t.Errorf("CountTrashedRoots = %d, want %d", count, len(want))
	}

	// limit / offset でページを切れる。offset が負なら 0 として扱う。
	page, err := repos.Sessions.ListTrashedRoots(ctx, 1, 1)
	if err != nil {
		t.Fatalf("ListTrashedRoots（ページ）が失敗しました: %v", err)
	}
	if len(page) != 1 || page[0].ID != "trash-new-a" {
		t.Errorf("2 件目だけのページ = %+v, want [trash-new-a]", page)
	}
	page, err = repos.Sessions.ListTrashedRoots(ctx, 2, -5)
	if err != nil {
		t.Fatalf("ListTrashedRoots（負オフセット）が失敗しました: %v", err)
	}
	if len(page) != 2 || page[0].ID != "trash-new-b" {
		t.Errorf("負オフセットのページ = %+v, want 先頭 2 件", page)
	}
	rest, err := repos.Sessions.ListTrashedRoots(ctx, 0, 2)
	if err != nil {
		t.Fatalf("ListTrashedRoots（上限なし・続き）が失敗しました: %v", err)
	}
	if len(rest) != 1 || rest[0].ID != "trash-old" {
		t.Errorf("上限なしの続き = %+v, want [trash-old]", rest)
	}
}

// TestCountLiveRootsByCWD は子・一時・削除済みを数えないことを確認する（計画書 §6.1）。
func TestCountLiveRootsByCWD(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	deletedAt := base

	seedRetentionSession(t, repos, repository.Session{
		ID: "live-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-2", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	parentID := "live-1"
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-child", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: &parentID,
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-ephemeral", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Ephemeral: true, CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "trashed-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &deletedAt,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "other-cwd", CWD: "/work/b", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})

	count, err := repos.Sessions.CountLiveRootsByCWD(ctx, "/work/a")
	if err != nil {
		t.Fatalf("CountLiveRootsByCWD が失敗しました: %v", err)
	}
	if count != 2 {
		t.Errorf("件数 = %d, want 2", count)
	}
	other, err := repos.Sessions.CountLiveRootsByCWD(ctx, "/work/b")
	if err != nil {
		t.Fatalf("CountLiveRootsByCWD（別 cwd）が失敗しました: %v", err)
	}
	if other != 1 {
		t.Errorf("別 cwd の件数 = %d, want 1", other)
	}
}

// TestListLiveRootsByCWDOldest は古い順＋同点時 id 順であることと、絞り込みを確認する（計画書 §6.1）。
func TestListLiveRootsByCWDOldest(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	deletedAt := base.Add(-2 * time.Hour)

	seedRetentionSession(t, repos, repository.Session{
		ID: "old-b", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "old-a", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "new-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base.Add(time.Hour),
	})
	parentID := "old-a"
	seedRetentionSession(t, repos, repository.Session{
		ID: "child-oldest", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: &parentID,
		CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour),
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "ephemeral-oldest", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		Ephemeral: true,
		CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour),
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "trashed-oldest", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour), DeletedAt: &deletedAt,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "other-cwd-oldest", CWD: "/work/b", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour),
	})

	all, err := repos.Sessions.ListLiveRootsByCWDOldest(ctx, "/work/a", 0)
	if err != nil {
		t.Fatalf("ListLiveRootsByCWDOldest が失敗しました: %v", err)
	}
	want := []string{"old-a", "old-b", "new-1"}
	if len(all) != len(want) {
		t.Fatalf("候補 = %+v, want %v", all, want)
	}
	for i, id := range want {
		if all[i].ID != id {
			t.Errorf("候補の %d 件目 = %q, want %q", i, all[i].ID, id)
		}
	}

	limited, err := repos.Sessions.ListLiveRootsByCWDOldest(ctx, "/work/a", 2)
	if err != nil {
		t.Fatalf("ListLiveRootsByCWDOldest（limit 付き）が失敗しました: %v", err)
	}
	if len(limited) != 2 || limited[0].ID != "old-a" || limited[1].ID != "old-b" {
		t.Errorf("limit 2 の候補 = %+v, want [old-a old-b]", limited)
	}
	// limit が負でも全件を返す。
	unlimited, err := repos.Sessions.ListLiveRootsByCWDOldest(ctx, "/work/a", -1)
	if err != nil {
		t.Fatalf("ListLiveRootsByCWDOldest（負 limit）が失敗しました: %v", err)
	}
	if len(unlimited) != len(want) {
		t.Errorf("負 limit の候補 = %+v, want %v", unlimited, want)
	}
}

// TestRestoreTreeNoRowUpdated は対象行が無ければ ErrNotFound になることを固定する（M3）。
func TestRestoreTreeNoRowUpdated(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	// 削除済みでない行は更新対象にならない。
	if err := repos.Sessions.RestoreTree(ctx, []string{"live-1"}, "live-1", base.Add(time.Hour)); err == nil {
		t.Fatal("保持中の行に対する RestoreTree が成功してしまいました")
	}
	// 存在しない行も更新対象にならない。
	if err := repos.Sessions.RestoreTree(ctx, []string{"missing-1"}, "missing-1", base.Add(time.Hour)); err == nil {
		t.Fatal("存在しない行に対する RestoreTree が成功してしまいました")
	}
	record, err := repos.Sessions.Get(ctx, "live-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !record.UpdatedAt.Equal(base) {
		t.Errorf("保持中行の updated_at = %v, want %v（据え置き）", record.UpdatedAt, base)
	}
}

// TestListLiveRootsByCWDOldestPage は offset 付きページングを固定する（M5）。
func TestListLiveRootsByCWDOldestPage(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"page-a", "page-b", "page-c"} {
		seedRetentionSession(t, repos, repository.Session{
			ID: id, CWD: "/work/page", Provider: "opencode-go", Model: "kimi-k3",
			CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Hour),
		})
	}
	first, err := repos.Sessions.ListLiveRootsByCWDOldestPage(ctx, "/work/page", 2, 0)
	if err != nil {
		t.Fatalf("1 ページ目: %v", err)
	}
	if len(first) != 2 || first[0].ID != "page-a" || first[1].ID != "page-b" {
		t.Errorf("1 ページ目 = %+v, want [page-a page-b]", first)
	}
	second, err := repos.Sessions.ListLiveRootsByCWDOldestPage(ctx, "/work/page", 2, 2)
	if err != nil {
		t.Fatalf("2 ページ目: %v", err)
	}
	if len(second) != 1 || second[0].ID != "page-c" {
		t.Errorf("2 ページ目 = %+v, want [page-c]", second)
	}
	beyond, err := repos.Sessions.ListLiveRootsByCWDOldestPage(ctx, "/work/page", 2, 10)
	if err != nil {
		t.Fatalf("範囲外ページ: %v", err)
	}
	if len(beyond) != 0 {
		t.Errorf("範囲外ページ = %+v, want 空", beyond)
	}
}

// TestListLiveCWDs は保持中ルートの distinct な cwd を昇順で返すことを確認する（第2期）。
func TestListLiveCWDs(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	deletedAt := base

	seedRetentionSession(t, repos, repository.Session{
		ID: "live-b-1", CWD: "/work/b", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-b-2", CWD: "/work/b", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-a-1", CWD: "/work/a", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base,
	})
	parentID := "live-a-1"
	// 子は cwd を持っていても数えない。
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-child", CWD: "/work/child-only", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: &parentID,
		CreatedAt: base, UpdatedAt: base,
	})
	// 一時セッションは数えない。
	seedRetentionSession(t, repos, repository.Session{
		ID: "live-ephemeral", CWD: "/work/ephemeral-only", Provider: "opencode-go", Model: "kimi-k3",
		Ephemeral: true, CreatedAt: base, UpdatedAt: base,
	})
	// 削除済みルートは数えない。
	seedRetentionSession(t, repos, repository.Session{
		ID: "trashed-1", CWD: "/work/trashed-only", Provider: "opencode-go", Model: "kimi-k3",
		CreatedAt: base, UpdatedAt: base, DeletedAt: &deletedAt,
	})

	cwds, err := repos.Sessions.ListLiveCWDs(ctx)
	if err != nil {
		t.Fatalf("ListLiveCWDs が失敗しました: %v", err)
	}
	want := []string{"/work/a", "/work/b"}
	if len(cwds) != len(want) {
		t.Fatalf("cwds = %v, want %v", cwds, want)
	}
	for i, cwd := range want {
		if cwds[i] != cwd {
			t.Errorf("cwds[%d] = %q, want %q", i, cwds[i], cwd)
		}
	}
}
