package run_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain はテスト終了時に goroutine のリークを検出する。
//
// run はターンごとに goroutine を起動するため、終端確定後に残っていないことを
// パッケージ全体で確かめる。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
