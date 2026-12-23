package run_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"freeman/internal/run"
)

// TestTokensAreSingleUse は予約トークンが 1 回だけ消費できることを固定する（R-WEB-11）。
func TestTokensAreSingleUse(t *testing.T) {
	tokens := run.NewTokens(time.Minute)
	token, err := tokens.Issue("turn-1")
	if err != nil {
		t.Fatalf("Issue が失敗しました: %v", err)
	}
	if token == "" {
		t.Fatal("空のトークンが発行されました")
	}
	turnID, err := tokens.Consume(token)
	if err != nil {
		t.Fatalf("Consume が失敗しました: %v", err)
	}
	if turnID != "turn-1" {
		t.Fatalf("ターン ID = %q, want turn-1", turnID)
	}
	if _, err := tokens.Consume(token); !errors.Is(err, run.ErrTokenInvalid) {
		t.Fatalf("再利用 = %v, want ErrTokenInvalid", err)
	}
	if tokens.Len() != 0 {
		t.Fatalf("未消費トークン = %d, want 0", tokens.Len())
	}
}

// TestTokensRejectExpiredAndUnknown は期限切れと未発行が 403 になることを固定する。
//
// 期限は仮想時間で進めるため、実時間の待ちは無い（testing/synctest）。
func TestTokensRejectExpiredAndUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tokens := run.NewTokens(time.Millisecond)
		token, err := tokens.Issue("turn-1")
		if err != nil {
			t.Fatalf("Issue が失敗しました: %v", err)
		}
		synctest.Sleep(10 * time.Millisecond)
		if _, err := tokens.Consume(token); !errors.Is(err, run.ErrTokenInvalid) {
			t.Fatalf("期限切れ = %v, want ErrTokenInvalid", err)
		}
		if _, err := tokens.Consume("unknown"); !errors.Is(err, run.ErrTokenInvalid) {
			t.Fatalf("未発行 = %v, want ErrTokenInvalid", err)
		}
		if _, err := tokens.Consume(""); !errors.Is(err, run.ErrTokenInvalid) {
			t.Fatalf("空トークン = %v, want ErrTokenInvalid", err)
		}
	})
}

// TestTokensPurgeExpired は期限切れの掃除を固定する。
func TestTokensPurgeExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tokens := run.NewTokens(time.Millisecond)
		if _, err := tokens.Issue("turn-1"); err != nil {
			t.Fatalf("Issue が失敗しました: %v", err)
		}
		synctest.Sleep(10 * time.Millisecond)
		if purged := tokens.Purge(); purged != 1 {
			t.Fatalf("Purge = %d, want 1", purged)
		}
		if tokens.Len() != 0 {
			t.Fatalf("未消費トークン = %d, want 0", tokens.Len())
		}
	})
}

// TestTokensStartPurgeReleasesExpiredAtStart は起動時に期限切れが解放されることを固定する。
func TestTokensStartPurgeReleasesExpiredAtStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tokens := run.NewTokens(time.Millisecond)
		if _, err := tokens.Issue("turn-1"); err != nil {
			t.Fatalf("Issue が失敗しました: %v", err)
		}
		if _, err := tokens.Issue("turn-2"); err != nil {
			t.Fatalf("Issue が失敗しました: %v", err)
		}
		synctest.Sleep(10 * time.Millisecond)

		// 定期実行の間隔より先に、開始時の掃除で解放されることを確かめる。
		done := tokens.StartPurge(ctx, time.Hour)
		synctest.Wait()
		if tokens.Len() != 0 {
			t.Fatalf("未消費トークン = %d, want 0", tokens.Len())
		}

		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("context の終了後も Purge の goroutine が終わりませんでした")
		}
	})
}

// TestTokensStartPurgeRepeatsPeriodically は定期実行で期限切れが解放されることを固定する。
func TestTokensStartPurgeRepeatsPeriodically(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tokens := run.NewTokens(30 * time.Millisecond)
		done := tokens.StartPurge(ctx, 5*time.Millisecond)
		if _, err := tokens.Issue("turn-1"); err != nil {
			t.Fatalf("Issue が失敗しました: %v", err)
		}
		if tokens.Len() != 1 {
			t.Fatalf("未消費トークン = %d, want 1", tokens.Len())
		}
		// 開始時の掃除では期限内なので、期限切れ後の定期実行で解放される。
		synctest.Sleep(35 * time.Millisecond)
		if tokens.Len() != 0 {
			t.Fatalf("未消費トークン = %d, want 0", tokens.Len())
		}

		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("context の終了後も Purge の goroutine が終わりませんでした")
		}
	})
}
