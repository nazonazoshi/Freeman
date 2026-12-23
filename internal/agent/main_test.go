package agent_test

import (
	"os"
	"testing"

	"go.uber.org/goleak"

	"freeman/internal/testutil"
)

// TestMain はテスト終了時に goroutine のリークを検出する。
//
// agent はターンごとに goroutine を起動するため、終端確定後に残っていないことを
// パッケージ全体で確かめる。
func TestMain(m *testing.M) {
	if testutil.RunToolHelper(os.Args[1:]) {
		return
	}
	goleak.VerifyTestMain(m)
}
