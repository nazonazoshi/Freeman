package session_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain はテスト終了時に goroutine のリークを検出する。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
