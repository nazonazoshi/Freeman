package repository_test

import (
	"testing"
	"time"

	"freeman/internal/repository"
)

// seedMenuSession は cwd・種別・一時フラグを指定してセッションを 1 行入れる。
func seedMenuSession(t *testing.T, repos *repository.Repos, id, cwd string, updatedAt time.Time) {
	t.Helper()
	if err := repos.Sessions.Create(t.Context(), repository.Session{
		ID:        id,
		CWD:       cwd,
		Provider:  "opencode-go",
		Model:     "kimi-k3",
		Kind:      repository.KindRoot,
		CreatedAt: updatedAt,
		UpdatedAt: updatedAt,
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
}

// TestListRecentPerCWD は cwd ごとに最新 10 件まで返し、ゴミ箱・一時・子セッションを
// 除外することを固定する。
func TestListRecentPerCWD(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Millisecond)

	// /a は 12 件。新しい順で s12..s03 の 10 件だけ残る。
	for i := 1; i <= 12; i++ {
		id := "a" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		seedMenuSession(t, repos, id, "/a", base.Add(time.Duration(i)*time.Minute))
	}
	// /a の除外対象。どれも一番新しい時刻にして、絞り込み漏れがあれば先頭に来るようにする。
	newer := base.Add(time.Hour)
	seedMenuSession(t, repos, "trashed", "/a", newer)
	if err := repos.Sessions.Trash(ctx, "trashed", newer); err != nil {
		t.Fatalf("セッションのゴミ箱移動に失敗しました: %v", err)
	}
	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "ephemeral", CWD: "/a", Provider: "p", Model: "m", Kind: repository.KindRoot,
		Ephemeral: true, CreatedAt: newer, UpdatedAt: newer,
	}); err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	parentID := "a12"
	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "child", CWD: "/a", Provider: "p", Model: "m", Kind: repository.KindSubagent,
		ParentID: &parentID, CreatedAt: newer, UpdatedAt: newer,
	}); err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}

	seedMenuSession(t, repos, "b1", "/b", base.Add(time.Minute))
	seedMenuSession(t, repos, "b2", "/b", base.Add(2*time.Minute))
	seedMenuSession(t, repos, "empty", "", base)

	got, err := repos.Sessions.ListRecentPerCWD(ctx, 10, "")
	if err != nil {
		t.Fatalf("ListRecentPerCWD が失敗しました: %v", err)
	}
	byCWD := map[string][]string{}
	for _, session := range got {
		byCWD[session.CWD] = append(byCWD[session.CWD], session.ID)
	}
	if len(byCWD["/a"]) != 10 {
		t.Fatalf("/a の件数 = %d, want 10: %v", len(byCWD["/a"]), byCWD["/a"])
	}
	wantA := []string{"a12", "a11", "a10", "a09", "a08", "a07", "a06", "a05", "a04", "a03"}
	for i, want := range wantA {
		if byCWD["/a"][i] != want {
			t.Errorf("/a[%d] = %q, want %q（更新の新しい順）", i, byCWD["/a"][i], want)
		}
	}
	if len(byCWD["/b"]) != 2 || byCWD["/b"][0] != "b2" {
		t.Errorf("/b = %v, want [b2 b1]", byCWD["/b"])
	}
	if len(byCWD[""]) != 1 || byCWD[""][0] != "empty" {
		t.Errorf("空 cwd = %v, want [empty]", byCWD[""])
	}
	if len(got) != 13 {
		t.Errorf("総件数 = %d, want 13（除外対象を含まない）", len(got))
	}

	empty, err := repos.Sessions.ListRecentPerCWD(ctx, 0, "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("limit=0 の結果 = %v, %v, want 空", empty, err)
	}

	// 現在のセッションを除いても、上限 10 件まで他のセッションが残る。
	withoutCurrent, err := repos.Sessions.ListRecentPerCWD(ctx, 10, "a12")
	if err != nil {
		t.Fatalf("除外付きの ListRecentPerCWD が失敗しました: %v", err)
	}
	byCWD = map[string][]string{}
	for _, session := range withoutCurrent {
		byCWD[session.CWD] = append(byCWD[session.CWD], session.ID)
	}
	if len(byCWD["/a"]) != 10 {
		t.Fatalf("除外後の /a の件数 = %d, want 10: %v", len(byCWD["/a"]), byCWD["/a"])
	}
	if byCWD["/a"][0] != "a11" || byCWD["/a"][9] != "a02" {
		t.Errorf("除外後の /a = %v, want a11..a02", byCWD["/a"])
	}
	for _, id := range byCWD["/a"] {
		if id == "a12" {
			t.Error("除外した現在のセッションが含まれています")
		}
	}
}

// TestSessionsListFiltersCWD は List の CWD フィルタが完全一致で絞ることを固定する。
func TestSessionsListFiltersCWD(t *testing.T) {
	repos := newRepos(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedMenuSession(t, repos, "s1", "/a", now)
	seedMenuSession(t, repos, "s2", "/b", now)

	cwd := "/a"
	got, err := repos.Sessions.List(t.Context(), repository.ListOptions{CWD: &cwd})
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("CWD 絞り込みの結果 = %+v, want s1 のみ", got)
	}
}
