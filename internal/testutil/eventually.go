// Package testutil はテスト専用の待ち合わせヘルパを提供する。
//
// 「そのうち起きるはず」を固定の time.Sleep で待つと、待ち時間は環境の速度に
// 左右され、失敗の切り分けもできなくなる（go-guidelines testing.md「Don't Sleep in Tests」）。
// ここでは条件が成立するまで短い間隔で再試行し、期限で打ち切る形に統一する。
package testutil

import "time"

const (
	// PollInterval は条件の再試行間隔。
	PollInterval = 20 * time.Millisecond
	// DefaultTimeout は条件待ちの既定の期限。
	DefaultTimeout = 5 * time.Second
)

// Eventually は cond が真になるまで待つ。期限までに真になれば true を返す。
//
// 失敗の理由をテスト側の文言で残せるよう、失敗は t.Fatal ではなく false で返す。
func Eventually(cond func() bool) bool {
	return EventuallyWithin(DefaultTimeout, cond)
}

// EventuallyWithin は timeout を期限に、cond が真になるまで待つ。
//
// 最初に cond を評価してから待つため、既に成立している条件では待たない。
func EventuallyWithin(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()
	for {
		if cond() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		<-ticker.C
	}
}
