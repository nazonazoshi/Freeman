package handler

import (
	"fmt"
	"testing"

	"freeman/internal/web/chat"

	"freeman/internal/i18n"
)

// TestSessionListManyTabs はタブが多い場合（17件）でも全グループが DTO 化され、
// 同名ラベルが親要素で区別できることを固定する（P1-2: 断片描画から DTO 検証へ移行）。
func TestSessionListManyTabs(t *testing.T) {
	t.Parallel()
	var rows []chat.SessionRow
	cwds := []string{
		"/home/ore/go_work/Freeman",
		"/home/ore/go_work/DigitalLFM",
		"/home/ore/go_work/very-long-project-name-that-is-long/worktree-alpha",
		"/a/proj", "/b/proj",
	}
	for i := range 12 {
		cwds = append(cwds, fmt.Sprintf("/home/ore/go_work/project-%02d", i))
	}
	for _, cwd := range cwds {
		rows = append(rows, chat.SessionRow{ID: "s-" + cwd, Title: "セッション " + cwd, CWD: cwd})
	}
	groups := toTopGroups(groupSessionsByCWD(rows), i18n.LocaleJA)
	if len(groups) != len(cwds) {
		t.Fatalf("グループ数 = %d, want %d", len(groups), len(cwds))
	}
	seenIDs := make(map[string]bool, len(groups))
	seenLabels := make(map[string]bool, len(groups))
	totalRows := 0
	for _, g := range groups {
		if seenIDs[g.ID] {
			t.Errorf("グループ ID %q が重複しています", g.ID)
		}
		seenIDs[g.ID] = true
		if seenLabels[g.Label] {
			t.Errorf("タブラベル %q が重複しています（一意化されていません）", g.Label)
		}
		seenLabels[g.Label] = true
		if g.Label == "" || g.Path == "" {
			t.Errorf("ラベル/パスが空です: %+v", g)
		}
		totalRows += len(g.Rows)
	}
	if totalRows != len(cwds) {
		t.Errorf("行総数 = %d, want %d", totalRows, len(cwds))
	}
	// 同名ラベル /a/proj と /b/proj は親要素込みで一意になる。
	if !seenLabels["a/proj"] || !seenLabels["b/proj"] {
		t.Errorf("同名ラベルが一意化されていません: %v", seenLabels)
	}
	if !seenLabels["Freeman"] || !seenLabels["DigitalLFM"] {
		t.Errorf("末尾ラベルがありません: %v", seenLabels)
	}
}

// TestSessionListNewSessionButtonPerCWD は DTO 側で、実在パスを持つグループだけが
// 新規セッション用に has_path=true になり、空 cwd のグループは false になることを固定する。
func TestSessionListNewSessionButtonPerCWD(t *testing.T) {
	t.Parallel()
	rows := []chat.SessionRow{
		{ID: "s1", Title: "一", CWD: "/tmp/proj-a"},
		{ID: "s2", Title: "二", CWD: "/tmp/proj-b"},
		{ID: "s3", Title: "三", CWD: ""},
	}
	groups := toTopGroups(groupSessionsByCWD(rows), i18n.LocaleJA)
	if len(groups) != 3 {
		t.Fatalf("グループ数 = %d, want 3", len(groups))
	}
	if !groups[0].HasPath || groups[0].Path != "/tmp/proj-a" {
		t.Errorf("グループ0 = %+v, want has_path=true path=/tmp/proj-a", groups[0])
	}
	if !groups[1].HasPath || groups[1].Path != "/tmp/proj-b" {
		t.Errorf("グループ1 = %+v, want has_path=true path=/tmp/proj-b", groups[1])
	}
	if groups[2].HasPath {
		t.Errorf("空 cwd のグループにも has_path=true が付いています: %+v", groups[2])
	}
}

// TestSessionListRunningInDTO は実行中フラグが DTO の running 値として固定されることを
// 確認する（旧 hidden 切替の描画検証の置き換え。Svelte の表示切替は Top.test.ts で固定）。
func TestSessionListRunningInDTO(t *testing.T) {
	t.Parallel()
	rows := []chat.SessionRow{
		{ID: "s-running", Title: "実行中セッション", CWD: "/tmp/proj", Running: true},
		{ID: "s-idle", Title: "待機中セッション", CWD: "/tmp/proj", Running: false},
	}
	groups := toTopGroups(groupSessionsByCWD(rows), i18n.LocaleJA)
	if len(groups) != 1 {
		t.Fatalf("グループ数 = %d, want 1", len(groups))
	}
	g := groups[0]
	if !g.Running {
		t.Error("実行中セッションを含むグループの running が false です（タブ印が出ません）")
	}
	if len(g.Rows) != 2 {
		t.Fatalf("行数 = %d, want 2", len(g.Rows))
	}
	if !g.Rows[0].Running {
		t.Errorf("実行中行 running = false, want true: %+v", g.Rows[0])
	}
	if g.Rows[1].Running {
		t.Errorf("待機行 running = true, want false: %+v", g.Rows[1])
	}
	if g.Rows[0].Children == nil || g.Rows[1].Children == nil {
		t.Error("children は空配列で返ること（null ではない）")
	}
}
