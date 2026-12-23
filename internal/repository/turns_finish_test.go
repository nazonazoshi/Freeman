package repository_test

import (
	"testing"
	"time"

	"freeman/internal/repository"
)

// TestTurnsFinishIfRunningOnlyUpdatesRunning は FinishIfRunning が running のときだけ書き込み、
// 確定済み・存在しないターンは上書きしないことを確認する。
func TestTurnsFinishIfRunningOnlyUpdatesRunning(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "s1", now)

	turn := repository.Turn{
		ID:        "turn-1",
		SessionID: "s1",
		Seq:       1,
		UserText:  "依頼",
		Status:    repository.TurnRunning,
		CostKnown: true,
		StartedAt: now,
	}
	if err := repos.Turns.Create(ctx, turn); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	cost := 0.25
	firstError := "失敗"
	updated, err := repos.Turns.FinishIfRunning(ctx, turn.ID, repository.TurnFinish{
		Status:           repository.TurnError,
		Error:            &firstError,
		PromptTokens:     11,
		CompletionTokens: 12,
		CostUSD:          &cost,
		CostKnown:        true,
		EndedAt:          now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("1 回目の FinishIfRunning が失敗しました: %v", err)
	}
	if !updated {
		t.Fatal("running のターンが更新されませんでした")
	}
	stored, err := repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.PromptTokens != 11 ||
		stored.CompletionTokens != 12 || stored.Error == nil || *stored.Error != firstError ||
		stored.CostUSD == nil || *stored.CostUSD != 0.25 || stored.EndedAt == nil {
		t.Errorf("1 回目の確定内容 = %+v", stored)
	}

	secondError := "二回目"
	updated, err = repos.Turns.FinishIfRunning(ctx, turn.ID, repository.TurnFinish{
		Status:           repository.TurnReplied,
		Error:            &secondError,
		PromptTokens:     99,
		CompletionTokens: 99,
		CostKnown:        true,
		EndedAt:          now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("2 回目の FinishIfRunning が失敗しました: %v", err)
	}
	if updated {
		t.Fatal("確定済みのターンが更新されました")
	}
	second, err := repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("2 回目後のターン取得に失敗しました: %v", err)
	}
	if second.Status != repository.TurnError || second.PromptTokens != 11 ||
		second.CompletionTokens != 12 || second.Error == nil || *second.Error != firstError ||
		second.CostUSD == nil || *second.CostUSD != 0.25 {
		t.Errorf("確定済みターンが上書きされました: %+v", second)
	}

	updated, err = repos.Turns.FinishIfRunning(ctx, "missing", repository.TurnFinish{
		Status:    repository.TurnError,
		CostKnown: true,
		EndedAt:   now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("存在しないターンの FinishIfRunning が失敗しました: %v", err)
	}
	if updated {
		t.Fatal("存在しないターンが更新されました")
	}
}
