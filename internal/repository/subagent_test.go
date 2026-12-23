package repository_test

import (
	"errors"
	"testing"
	"time"

	"freeman/internal/db"
	"freeman/internal/repository"
)

func TestSessionsSubagentColumnsRoundTrip(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)

	turn := repository.Turn{
		ID: "turn-1", SessionID: "parent", Seq: 1, UserText: "依頼",
		Status: repository.TurnRunning, StartedAt: now,
	}
	if err := repos.Turns.Create(ctx, turn); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}

	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "child", CWD: "/tmp/child", Provider: "openrouter", Model: "alpha/model",
		Kind:         repository.KindSubagent,
		ParentID:     new("parent"),
		ParentTurnID: new("turn-1"),
		Preset:       new("上位サブ"),
		CreatedAt:    now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}

	child, err := repos.Sessions.Get(ctx, "child")
	if err != nil {
		t.Fatalf("子セッションの取得に失敗しました: %v", err)
	}
	if child.Kind != repository.KindSubagent {
		t.Errorf("kind = %q, want %q", child.Kind, repository.KindSubagent)
	}
	if child.ParentID == nil || *child.ParentID != "parent" {
		t.Errorf("parent_id = %v, want parent", child.ParentID)
	}
	if child.ParentTurnID == nil || *child.ParentTurnID != "turn-1" {
		t.Errorf("parent_turn_id = %v, want turn-1", child.ParentTurnID)
	}
	if child.Preset == nil || *child.Preset != "上位サブ" {
		t.Errorf("preset = %v, want 上位サブ", child.Preset)
	}

	// Kind を指定しない既存経路は root になる。
	parent, err := repos.Sessions.Get(ctx, "parent")
	if err != nil {
		t.Fatalf("親セッションの取得に失敗しました: %v", err)
	}
	if parent.Kind != repository.KindRoot {
		t.Errorf("kind = %q, want %q", parent.Kind, repository.KindRoot)
	}
	if parent.ParentID != nil || parent.ParentTurnID != nil || parent.Preset != nil {
		t.Errorf("通常セッションのサブエージェント列 = %+v", parent)
	}

	// migration が入れた既定値（kind を書かない INSERT）も root になる。
	if _, err := repos.DB.ExecContext(ctx,
		`INSERT INTO sessions (id, cwd, provider, model, created_at, updated_at)
		 VALUES ('legacy', '/tmp/legacy', 'opencode-go', 'kimi-k3', ?, ?)`,
		db.FormatTime(now), db.FormatTime(now)); err != nil {
		t.Fatalf("既存行の挿入に失敗しました: %v", err)
	}
	legacy, err := repos.Sessions.Get(ctx, "legacy")
	if err != nil {
		t.Fatalf("既存行の取得に失敗しました: %v", err)
	}
	if legacy.Kind != repository.KindRoot {
		t.Errorf("既定値の kind = %q, want %q", legacy.Kind, repository.KindRoot)
	}
}

// TestChildrenReturnsLiveChildren は子セッションの取得と削除済みの除外を確認する。
func TestChildrenReturnsLiveChildren(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "other", now)

	childIDs := []string{"child-a", "child-b", "child-c"}
	for _, id := range childIDs {
		if err := repos.Sessions.Create(ctx, repository.Session{
			ID: id, CWD: "/tmp/" + id, Provider: "opencode-go", Model: "kimi-k3",
			Kind: repository.KindSubagent, ParentID: new("parent"),
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("子セッションの作成に失敗しました: %v", err)
		}
	}
	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "child-of-other", CWD: "/tmp/x", Provider: "opencode-go", Model: "kimi-k3",
		Kind: repository.KindSubagent, ParentID: new("other"),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("別の子セッションの作成に失敗しました: %v", err)
	}
	if err := repos.Sessions.Trash(ctx, "child-b", now.Add(time.Second)); err != nil {
		t.Fatalf("子セッションの削除に失敗しました: %v", err)
	}

	children, err := repos.Sessions.Children(ctx, "parent")
	if err != nil {
		t.Fatalf("Children が失敗しました: %v", err)
	}
	if len(children) != 2 {
		t.Fatalf("子セッション数 = %d, want 2（削除済みは除く）", len(children))
	}
	for i, want := range []string{"child-a", "child-c"} {
		if children[i].ID != want {
			t.Errorf("子セッション[%d] = %q, want %q", i, children[i].ID, want)
		}
	}
}

// TestSubagentRunsRoundTrip は Create → Get → Finish と一覧・ラベルの往復を確認する。
func TestSubagentRunsRoundTrip(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "child-1", now)
	seedSession(t, repos, "child-2", now)
	if err := repos.Turns.Create(ctx, repository.Turn{
		ID: "child-turn-1", SessionID: "child-1", Seq: 1, UserText: "調査",
		Status: repository.TurnRunning, StartedAt: now,
	}); err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}

	first := repository.Run{
		ID: "sub_aaaa0001", ParentSessionID: "parent", ChildSessionID: "child-1",
		Preset: new("上位サブ"), Label: new("backend"),
		Task: "調査", Provider: "openrouter", Model: "alpha/model",
		Status: repository.RunRunning, StartedAt: now,
	}
	if err := repos.SubagentRuns.Create(ctx, first); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}
	second := repository.Run{
		ID: "sub_aaaa0002", ParentSessionID: "parent", ChildSessionID: "child-2",
		Label: new("frontend"), Task: "実装", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunRunning, StartedAt: now.Add(time.Second),
	}
	if err := repos.SubagentRuns.Create(ctx, second); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}

	stored, err := repos.SubagentRuns.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("run の取得に失敗しました: %v", err)
	}
	if stored.Preset == nil || *stored.Preset != "上位サブ" {
		t.Errorf("preset = %v, want 上位サブ", stored.Preset)
	}
	if stored.Label == nil || *stored.Label != "backend" {
		t.Errorf("label = %v, want backend", stored.Label)
	}
	if stored.Status != repository.RunRunning || stored.EndedAt != nil || stored.NotifiedAt != nil {
		t.Errorf("実行中の run = %+v", stored)
	}
	if stored.CostUSD != nil {
		t.Errorf("cost_usd = %v, want nil", stored.CostUSD)
	}

	cost := 0.0123
	turnID := "child-turn-1"
	end := now.Add(2 * time.Second)
	if err := repos.SubagentRuns.Finish(ctx, first.ID, repository.RunFinish{
		ChildTurnID: &turnID,
		Status:      repository.RunCompleted,
		Calls:       3, PromptTokens: 10, CompletionTokens: 20, CachedTokens: 5,
		CostUSD: &cost, EndedAt: end, NotifiedAt: &end,
	}); err != nil {
		t.Fatalf("run の確定に失敗しました: %v", err)
	}
	stored, err = repos.SubagentRuns.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("確定後の取得に失敗しました: %v", err)
	}
	if stored.Status != repository.RunCompleted || stored.Calls != 3 ||
		stored.PromptTokens != 10 || stored.CompletionTokens != 20 || stored.CachedTokens != 5 {
		t.Errorf("確定後の run = %+v", stored)
	}
	if stored.ChildTurnID == nil || *stored.ChildTurnID != turnID {
		t.Errorf("child_turn_id = %v, want %s", stored.ChildTurnID, turnID)
	}
	if stored.CostUSD == nil || *stored.CostUSD != cost {
		t.Errorf("cost_usd = %v, want %v", stored.CostUSD, cost)
	}
	if stored.EndedAt == nil || !stored.EndedAt.Equal(end) {
		t.Errorf("ended_at = %v, want %v", stored.EndedAt, end)
	}
	// 第1期の foreground run は notified_at = ended_at（R-SUB-17a）。
	if stored.NotifiedAt == nil || !stored.NotifiedAt.Equal(end) {
		t.Errorf("notified_at = %v, want %v", stored.NotifiedAt, end)
	}

	if err := repos.SubagentRuns.Finish(ctx, "missing", repository.RunFinish{
		Status: repository.RunCompleted, EndedAt: end,
	}); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("存在しない run の確定 err = %v, want ErrNotFound", err)
	}

	runs, err := repos.SubagentRuns.ListByParent(ctx, "parent")
	if err != nil {
		t.Fatalf("ListByParent が失敗しました: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("run 数 = %d, want 2", len(runs))
	}
	if runs[0].ID != second.ID {
		t.Errorf("並び順が開始日時の降順ではありません: %+v", runs)
	}

	labels, err := repos.SubagentRuns.LabelsByChildSessions(ctx, []string{"child-1", "child-2", "child-3"})
	if err != nil {
		t.Fatalf("LabelsByChildSessions が失敗しました: %v", err)
	}
	if labels["child-1"] != "backend" || labels["child-2"] != "frontend" {
		t.Errorf("labels = %v", labels)
	}
	if _, ok := labels["child-3"]; ok {
		t.Errorf("run の無い子セッションが labels に現れています: %v", labels)
	}
	empty, err := repos.SubagentRuns.LabelsByChildSessions(ctx, nil)
	if err != nil {
		t.Fatalf("空の LabelsByChildSessions が失敗しました: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("空の labels = %v", empty)
	}
}

// TestLabelsByChildSessionsReturnsLatest は複数 run がある子セッションで
// 最新 run のラベルを返すことを確認する。
func TestLabelsByChildSessionsReturnsLatest(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "child", now)

	for i, label := range []string{"古い", "新しい"} {
		if err := repos.SubagentRuns.Create(ctx, repository.Run{
			ID: "sub_latest000" + string(rune('1'+i)), ParentSessionID: "parent",
			ChildSessionID: "child", Label: new(label), Task: "調査",
			Provider: "opencode-go", Model: "kimi-k3", Status: repository.RunCompleted,
			StartedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("run の作成に失敗しました: %v", err)
		}
	}
	labels, err := repos.SubagentRuns.LabelsByChildSessions(ctx, []string{"child"})
	if err != nil {
		t.Fatalf("LabelsByChildSessions が失敗しました: %v", err)
	}
	if labels["child"] != "新しい" {
		t.Errorf("label = %q, want 新しい", labels["child"])
	}
}

// TestTrashTreeIgnoresAlreadyTrashed は、対象がすべて削除済みでも TrashTree が
// エラーにしないことを確認する（呼び出し側が対象を収集してから渡すため）。
func TestTrashTreeIgnoresAlreadyTrashed(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "child", now)
	targets := []string{"parent", "child"}

	if err := repos.Sessions.TrashTree(ctx, targets, now); err != nil {
		t.Fatalf("TrashTree が失敗しました: %v", err)
	}
	// 2 回目は対象がすべて deleted_at を持ち、affected 件数が 0 になる。
	if err := repos.Sessions.TrashTree(ctx, targets, now.Add(time.Second)); err != nil {
		t.Fatalf("削除済みの行への TrashTree が失敗しました: %v", err)
	}
	for _, id := range targets {
		record, err := repos.Sessions.Get(ctx, id)
		if err != nil {
			t.Fatalf("セッション %s の取得に失敗しました: %v", id, err)
		}
		if record.DeletedAt == nil || !record.DeletedAt.Equal(now) {
			t.Errorf("セッション %s の deleted_at = %v, want %v", id, record.DeletedAt, now)
		}
	}

	// 対象が空なら何もしない。
	if err := repos.Sessions.TrashTree(ctx, nil, now); err != nil {
		t.Errorf("空の対象の TrashTree が失敗しました: %v", err)
	}
}

// TestLabelsByChildSessionsSkipsOlderLabel は、最新 run の label が NULL のときに
// 古い run の label を返さないことを確認する。
func TestLabelsByChildSessionsSkipsOlderLabel(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "child", now)

	older := repository.Run{
		ID: "sub_null00001", ParentSessionID: "parent", ChildSessionID: "child",
		Label: new("古い"), Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunCompleted, StartedAt: now,
	}
	if err := repos.SubagentRuns.Create(ctx, older); err != nil {
		t.Fatalf("古い run の作成に失敗しました: %v", err)
	}
	newer := repository.Run{
		ID: "sub_null00002", ParentSessionID: "parent", ChildSessionID: "child",
		Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunCompleted, StartedAt: now.Add(time.Second),
	}
	if err := repos.SubagentRuns.Create(ctx, newer); err != nil {
		t.Fatalf("新しい run の作成に失敗しました: %v", err)
	}

	labels, err := repos.SubagentRuns.LabelsByChildSessions(ctx, []string{"child"})
	if err != nil {
		t.Fatalf("LabelsByChildSessions が失敗しました: %v", err)
	}
	if label, ok := labels["child"]; ok {
		t.Errorf("最新 run の label が NULL なのに古い label を返しました: %q", label)
	}
}

// TestSubagentRunsAsyncUnnotified は async 列の往復と未通知クエリを確認する（第2期 M6-1）。
func TestSubagentRunsAsyncUnnotified(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "child", now)
	seedSession(t, repos, "other", now)

	ended := now.Add(30 * time.Second)
	// async・未通知・終了済み（対象）
	asyncRun := repository.Run{
		ID: "sub_async001", ParentSessionID: "parent", ChildSessionID: "child",
		Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, Async: true,
	}
	if err := repos.SubagentRuns.Create(ctx, asyncRun); err != nil {
		t.Fatalf("async run の作成に失敗しました: %v", err)
	}
	// foreground（対象外）
	fgRun := repository.Run{
		ID: "sub_fg000001", ParentSessionID: "parent", ChildSessionID: "child",
		Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, NotifiedAt: &ended,
	}
	if err := repos.SubagentRuns.Create(ctx, fgRun); err != nil {
		t.Fatalf("foreground run の作成に失敗しました: %v", err)
	}
	// async だが実行中（ended_at が無いので対象外）
	runningRun := repository.Run{
		ID: "sub_running1", ParentSessionID: "parent", ChildSessionID: "child",
		Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunRunning, StartedAt: now, Async: true,
	}
	if err := repos.SubagentRuns.Create(ctx, runningRun); err != nil {
		t.Fatalf("running run の作成に失敗しました: %v", err)
	}
	// 他親の未通知（対象外）
	otherRun := repository.Run{
		ID: "sub_other001", ParentSessionID: "other", ChildSessionID: "child",
		Task: "調査", Provider: "opencode-go", Model: "kimi-k3",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, Async: true,
	}
	if err := repos.SubagentRuns.Create(ctx, otherRun); err != nil {
		t.Fatalf("他親 run の作成に失敗しました: %v", err)
	}

	got, err := repos.SubagentRuns.Get(ctx, "sub_async001")
	if err != nil {
		t.Fatalf("Get が失敗しました: %v", err)
	}
	if !got.Async {
		t.Error("async 列が true で往復していません")
	}
	gotFG, err := repos.SubagentRuns.Get(ctx, "sub_fg000001")
	if err != nil {
		t.Fatalf("foreground の取得に失敗しました: %v", err)
	}
	if gotFG.Async {
		t.Error("foreground run の async が true になっています")
	}

	unnotified, err := repos.SubagentRuns.ListUnnotified(ctx, "parent")
	if err != nil {
		t.Fatalf("ListUnnotified が失敗しました: %v", err)
	}
	if len(unnotified) != 1 || unnotified[0].ID != "sub_async001" {
		t.Fatalf("ListUnnotified = %+v, want [sub_async001]", unnotified)
	}

	// MarkNotified は冪等で、2 回目は 0 件。
	n, err := repos.SubagentRuns.MarkNotified(ctx, []string{"sub_async001"}, ended.Add(time.Second))
	if err != nil {
		t.Fatalf("MarkNotified が失敗しました: %v", err)
	}
	if n != 1 {
		t.Errorf("MarkNotified の更新件数 = %d, want 1", n)
	}
	n, err = repos.SubagentRuns.MarkNotified(ctx, []string{"sub_async001"}, ended.Add(2*time.Second))
	if err != nil {
		t.Fatalf("MarkNotified（2 回目）が失敗しました: %v", err)
	}
	if n != 0 {
		t.Errorf("MarkNotified（2 回目）の更新件数 = %d, want 0", n)
	}
	unnotified, err = repos.SubagentRuns.ListUnnotified(ctx, "parent")
	if err != nil {
		t.Fatalf("ListUnnotified（確定後）が失敗しました: %v", err)
	}
	if len(unnotified) != 0 {
		t.Errorf("確定後の未通知 = %+v, want 空", unnotified)
	}

	// 空 ids は SQL を発行せず 0。
	n, err = repos.SubagentRuns.MarkNotified(ctx, nil, ended)
	if err != nil || n != 0 {
		t.Errorf("MarkNotified（空） = %d, %v, want 0, nil", n, err)
	}

	// ListRecentByParent は新しい順に limit 件で切り詰める。limit<=0 では空。
	recent, err := repos.SubagentRuns.ListRecentByParent(ctx, "parent", 2)
	if err != nil {
		t.Fatalf("ListRecentByParent が失敗しました: %v", err)
	}
	if len(recent) != 2 {
		t.Fatalf("ListRecentByParent の件数 = %d, want 2", len(recent))
	}
	recent, err = repos.SubagentRuns.ListRecentByParent(ctx, "parent", 0)
	if err != nil {
		t.Fatalf("ListRecentByParent（0）が失敗しました: %v", err)
	}
	if len(recent) != 0 {
		t.Errorf("ListRecentByParent（0）の件数 = %d, want 0", len(recent))
	}
}
