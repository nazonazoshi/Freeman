package chat

import (
	"strings"
	"testing"

	"freeman/internal/transcript"
)

func TestFormatHistoryForSummaryKeepsWholeHandoffSummary(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("あ", 3000)
	got := formatHistoryForSummary([]transcript.Message{{
		Role:    transcript.RoleUser,
		Content: transcript.TextContent(transcript.HandoffSummaryPrefix + body),
	}})
	if !strings.HasPrefix(got, "[summary]\n") || !strings.Contains(got, body) {
		t.Errorf("引き継ぎ要約が切り詰められています: 長さ=%d", len([]rune(got)))
	}
}
