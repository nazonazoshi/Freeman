package chat_test

import (
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/session"
)

// TestSubagentRunsView は未通知件数と DTO 変換を確認する（T2-09 / §8.1）。
func TestSubagentRunsView(t *testing.T) {
	f := newFixture(t, 4)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("fake-model")
	child := f.createSession("fake-model")
	now := time.Now().UTC().Truncate(time.Millisecond)
	ended := now.Add(10 * time.Second)

	// 未通知の async 完了行。
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_view0001", ParentSessionID: parent.ID(), ChildSessionID: child.ID(),
		Task: "調べる", Provider: "fake", Model: "fake-model",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, Async: true,
	}); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}
	// 通知済みの foreground 行（未通知に数えない）。
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_view0002", ParentSessionID: parent.ID(), ChildSessionID: child.ID(),
		Task: "調べる2", Provider: "fake", Model: "fake-model",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, NotifiedAt: &ended,
	}); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}

	view, err := f.service.SubagentRuns(t.Context(), parent.ID())
	if err != nil {
		t.Fatalf("SubagentRuns が失敗しました: %v", err)
	}
	if len(view.Runs) != 2 {
		t.Fatalf("Runs = %d 件, want 2", len(view.Runs))
	}
	if view.Unnotified != 1 {
		t.Fatalf("Unnotified = %d, want 1", view.Unnotified)
	}
	for _, run := range view.Runs {
		if run.ID == "sub_view0001" {
			if !run.Async {
				t.Errorf("sub_view0001 行 = %+v", run)
			}
			if run.ElapsedMS != 10000 {
				t.Errorf("ElapsedMS = %d, want 10000", run.ElapsedMS)
			}
		}
	}
}

// TestSubagentRunsEmpty は子が無い親で空を返すことを確認する。
func TestSubagentRunsEmpty(t *testing.T) {
	f := newFixture(t, 4)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("fake-model")
	view, err := f.service.SubagentRuns(t.Context(), parent.ID())
	if err != nil {
		t.Fatalf("SubagentRuns が失敗しました: %v", err)
	}
	if len(view.Runs) != 0 || view.Unnotified != 0 {
		t.Fatalf("空の親の view = %+v", view)
	}
}

// TestSubagentRunsViewName はパネル左端の名前の優先順位を確認する。
// label → preset → 子タイトル → 【無題】の順。
// preset はパネルで別カラムとして先頭に出すため、Name にはラベルを優先する。
func TestSubagentRunsViewName(t *testing.T) {
	f := newFixture(t, 4)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("fake-model")
	now := time.Now().UTC().Truncate(time.Millisecond)
	ended := now.Add(time.Second)

	// 子を名前の候補ごとに用意する（label 有り / preset 有り / タイトルのみ / どれも無し）。
	cases := []struct {
		id, want, label, preset, title string
	}{
		{id: "sub_name0001", want: "ラベル名", label: "ラベル名", preset: "プリセット名", title: "タイトル名"},
		{id: "sub_name0002", want: "プリセット名", label: "", preset: "プリセット名", title: "タイトル名"},
		{id: "sub_name0003", want: "タイトル名", label: "", preset: "", title: "タイトル名"},
		{id: "sub_name0004", want: "【無題】", label: "", preset: "", title: ""},
	}
	for _, c := range cases {
		child, err := f.sessions.Create(t.Context(), session.CreateInput{
			CWD: f.cwd, Provider: "fake", Model: "fake-model",
			Kind: "subagent", ParentID: parent.ID(), Preset: c.preset, Title: c.title,
		})
		if err != nil {
			t.Fatalf("子の作成に失敗しました: %v", err)
		}
		run := repository.Run{
			ID: c.id, ParentSessionID: parent.ID(), ChildSessionID: child.ID(),
			Task: "タスク本文", Provider: "fake", Model: "fake-model",
			Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended,
		}
		if c.label != "" {
			run.Label = &c.label
		}
		if c.preset != "" {
			run.Preset = &c.preset
		}
		if err := f.repos.SubagentRuns.Create(t.Context(), run); err != nil {
			t.Fatalf("run の作成に失敗しました: %v", err)
		}
	}

	view, err := f.service.SubagentRuns(t.Context(), parent.ID())
	if err != nil {
		t.Fatalf("SubagentRuns が失敗しました: %v", err)
	}
	got := make(map[string]string, len(view.Runs))
	for _, run := range view.Runs {
		got[run.ID] = run.Name
	}
	for _, c := range cases {
		if got[c.id] != c.want {
			t.Errorf("%s の Name = %q, want %q", c.id, got[c.id], c.want)
		}
	}
}

// TestSubagentRunsViewNameTruncated は表示名が 20 ルーンで切り詰められることを確認する。
func TestSubagentRunsViewNameTruncated(t *testing.T) {
	f := newFixture(t, 4)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("fake-model")
	now := time.Now().UTC().Truncate(time.Millisecond)
	ended := now.Add(time.Second)
	longTitle := "subagent: " + strings.Repeat("あ", 30)
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "fake-model",
		Kind: "subagent", ParentID: parent.ID(), Title: longTitle,
	})
	if err != nil {
		t.Fatalf("子の作成に失敗しました: %v", err)
	}
	// label は無いので、子タイトル（接頭辞を落として 20 ルーン + …）が名前になる。
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_name0005", ParentSessionID: parent.ID(), ChildSessionID: child.ID(),
		Task: "タスク本文", Provider: "fake", Model: "fake-model",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}
	view, err := f.service.SubagentRuns(t.Context(), parent.ID())
	if err != nil {
		t.Fatalf("SubagentRuns が失敗しました: %v", err)
	}
	want := strings.Repeat("あ", 20) + "…"
	if got := view.Runs[0].Name; got != want {
		t.Fatalf("Name = %q, want %q", got, want)
	}
}
