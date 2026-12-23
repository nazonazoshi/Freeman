package provider_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain はテスト終了時に goroutine のリークを検出する。
//
// provider はストリームごとに読み取り goroutine を起動するため、終端後に
// 残っていないことをパッケージ全体で確かめる。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
