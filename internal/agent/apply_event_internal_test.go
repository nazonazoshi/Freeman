package agent

import (
	"testing"

	"freeman/internal/provider"
)

// TestApplyEventSnapshotResetsUsage は再基準化で旧試行の利用量を破棄することを確認する（R-PRV-15）。
func TestApplyEventSnapshotResetsUsage(t *testing.T) {
	a := &Agent{}
	response := &modelResponse{
		Text:  "旧試行の本文",
		Usage: &provider.Usage{PromptTokens: 99, CompletionTokens: 10, TotalTokens: 109},
	}
	if err := a.applyEvent(response, provider.Event{Kind: provider.EventSnapshot, Text: "再基準化"}); err != nil {
		t.Fatalf("applyEvent が失敗しました: %v", err)
	}
	if response.Text != "再基準化" {
		t.Errorf("Text = %q, want 再基準化", response.Text)
	}
	if response.Usage != nil {
		t.Errorf("Usage = %+v, want nil", response.Usage)
	}

	// EventDone に利用量が無い場合も、再試行前の利用量を残さない。
	response.Usage = &provider.Usage{PromptTokens: 88, TotalTokens: 88}
	if err := a.applyEvent(response, provider.Event{Kind: provider.EventDone, Text: "確定"}); err != nil {
		t.Fatalf("EventDone の applyEvent が失敗しました: %v", err)
	}
	if response.Usage != nil {
		t.Errorf("EventDone 後の Usage = %+v, want nil", response.Usage)
	}
}
