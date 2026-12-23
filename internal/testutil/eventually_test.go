package testutil_test

import (
	"testing"
	"time"

	"freeman/internal/testutil"
)

// TestEventuallyReturnsTrueWhenAlreadyMet は既に成立した条件で待たないことを固定する。
func TestEventuallyReturnsTrueWhenAlreadyMet(t *testing.T) {
	calls := 0
	start := time.Now()
	if !testutil.Eventually(func() bool {
		calls++
		return true
	}) {
		t.Fatal("成立済みの条件で false が返りました")
	}
	if calls != 1 {
		t.Fatalf("cond の呼び出し回数 = %d, want 1", calls)
	}
	if elapsed := time.Since(start); elapsed >= testutil.PollInterval {
		t.Fatalf("成立済みの条件で %v 待ちました", elapsed)
	}
}

// TestEventuallyWaitsForLaterCondition は後から成立する条件を待つことを固定する。
func TestEventuallyWaitsForLaterCondition(t *testing.T) {
	calls := 0
	if !testutil.Eventually(func() bool {
		calls++
		return calls >= 3
	}) {
		t.Fatal("条件が成立しませんでした")
	}
	if calls != 3 {
		t.Fatalf("cond の呼び出し回数 = %d, want 3", calls)
	}
}

// TestEventuallyWithinGivesUpAtDeadline は期限を過ぎたら false を返すことを固定する。
func TestEventuallyWithinGivesUpAtDeadline(t *testing.T) {
	start := time.Now()
	if testutil.EventuallyWithin(2*testutil.PollInterval, func() bool { return false }) {
		t.Fatal("成立しない条件で true が返りました")
	}
	if elapsed := time.Since(start); elapsed < 2*testutil.PollInterval {
		t.Fatalf("期限より早く打ち切りました: %v", elapsed)
	}
}
