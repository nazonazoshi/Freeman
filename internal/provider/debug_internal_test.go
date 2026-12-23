package provider

import (
	"io"
	"log/slog"
	"strconv"
	"testing"
)

// TestDebugSizeLabelInternal は本文のサイズ表記を確認する。
// 1 MiB 以下は「全 N バイト」、超過は「全 N バイト中 先頭 M バイト」。
func TestDebugSizeLabelInternal(t *testing.T) {
	tests := []struct {
		size int
		want string
	}{
		{0, "全 0 バイト"},
		{100, "全 100 バイト"},
		{debugBodyLimit, "全 " + strconv.Itoa(debugBodyLimit) + " バイト"},
		{debugBodyLimit + 1, "全 " + strconv.Itoa(debugBodyLimit+1) + " バイト中 先頭 " + strconv.Itoa(debugBodyLimit) + " バイト"},
	}
	for _, tc := range tests {
		if got := debugSizeLabel(tc.size); got != tc.want {
			t.Errorf("debugSizeLabel(%d) = %q, want %q", tc.size, got, tc.want)
		}
	}
}

// TestDebugBodyLimitsAtLimit は debugBody が上限ちょうどで切れないことを確認する。
func TestDebugBodyLimitsAtLimit(t *testing.T) {
	client := &Client{debugLog: true, debug: io.Discard, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := make([]byte, debugBodyLimit+10)
	for i := range body {
		body[i] = byte('a' + i%26)
	}
	got := client.debugBody(body)
	if len(got) != debugBodyLimit {
		t.Errorf("debugBody の長さ = %d, want %d（上限ちょうど）", len(got), debugBodyLimit)
	}
}
