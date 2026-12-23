package repository_test

import (
	"errors"
	"testing"
	"time"

	"freeman/internal/repository"
)

func TestActionRunsRoundTripAndParentScope(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "parent", now)
	seedSession(t, repos, "other-parent", now)
	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "ephemeral", CWD: "/tmp", Provider: "p", Model: "m", Ephemeral: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	stored, err := repos.Sessions.Get(ctx, "ephemeral")
	if err != nil || !stored.Ephemeral {
		t.Fatalf("ephemeral の往復 = %+v, %v", stored, err)
	}
	listed, err := repos.Sessions.List(ctx, repository.ListOptions{ExcludeEphemeral: true})
	if err != nil {
		t.Fatalf("通常一覧の取得に失敗しました: %v", err)
	}
	for _, item := range listed {
		if item.Ephemeral {
			t.Fatal("除外一覧に一時セッションが含まれています")
		}
	}

	run := repository.ActionRun{
		ID: "act_12345678", ParentSessionID: "parent", EphemeralSessionID: "ephemeral",
		Action: "git.status", Title: "ステータス確認", Status: repository.ActionRunRunning,
		ParamsJSON: `{"cwd":"/tmp"}`, CostKnown: true, CreatedAt: now,
	}
	if err := repos.ActionRuns.Create(ctx, run); err != nil {
		t.Fatalf("ActionRuns.Create が失敗しました: %v", err)
	}
	if err := repos.Turns.Create(ctx, repository.Turn{
		ID: "turn-1", SessionID: "ephemeral", Seq: 1, Status: repository.TurnRunning,
		CostKnown: true, StartedAt: now,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if err := repos.ActionRuns.SetTurnID(ctx, run.ID, "turn-1"); err != nil {
		t.Fatalf("SetTurnID が失敗しました: %v", err)
	}
	cost := 0.25
	ended := now.Add(time.Second)
	if err := repos.ActionRuns.Finish(ctx, run.ID, repository.ActionRunFinish{
		Status: repository.ActionRunCompleted, ResultText: "変更なし", PromptTokens: 10,
		CompletionTokens: 5, CostUSD: &cost, CostKnown: true, EndedAt: ended,
	}); err != nil {
		t.Fatalf("ActionRuns.Finish が失敗しました: %v", err)
	}
	got, err := repos.ActionRuns.GetForParent(ctx, "parent", run.ID)
	if err != nil {
		t.Fatalf("GetForParent が失敗しました: %v", err)
	}
	if got.TurnID != "turn-1" || got.Status != repository.ActionRunCompleted || got.ResultText != "変更なし" ||
		got.PromptTokens != 10 || got.CompletionTokens != 5 || got.CostUSD == nil || *got.CostUSD != cost ||
		got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Errorf("実行結果の往復 = %+v", got)
	}
	if _, err := repos.ActionRuns.GetForParent(ctx, "other-parent", run.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("他親からの取得 = %v, want ErrNotFound", err)
	}
	running, err := repos.ActionRuns.ListRunning(ctx)
	if err != nil || len(running) != 0 {
		t.Errorf("確定後の ListRunning = %+v, %v", running, err)
	}
	if err := repos.Sessions.Create(ctx, repository.Session{
		ID: "persistent", CWD: "/tmp", Provider: "p", Model: "m", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("永続セッションの作成に失敗しました: %v", err)
	}
	if err := repos.ActionRuns.Create(ctx, repository.ActionRun{
		ID: "act_running", ParentSessionID: "parent", EphemeralSessionID: "persistent",
		Action: "session.create", Title: "実行中", Status: repository.ActionRunRunning,
		CostKnown: true, CreatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("running レコードの作成に失敗しました: %v", err)
	}
	running, err = repos.ActionRuns.ListRunning(ctx)
	if err != nil || len(running) != 1 || running[0].ID != "act_running" {
		t.Errorf("ListRunning = %+v, %v", running, err)
	}
}
