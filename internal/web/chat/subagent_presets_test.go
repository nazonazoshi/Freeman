package chat_test

import (
	"testing"

	"freeman/internal/config"
)

// TestSetSubagentPresetsRefreshesExistingSessions はプリセット保存時に既存セッションの
// スナップショットまで更新され、次のターン（tool_search / tool_invoke の時点）から
// 新しい一覧が見えることを確認する（R-SUB-22）。
func TestSetSubagentPresetsRefreshesExistingSessions(t *testing.T) {
	f := newFixture(t, 4)
	f.useProvider("http://127.0.0.1:1", "", "")
	sess := f.createSession("fake-model")

	presets := []config.SubagentPreset{{
		Name:        "レビュー係",
		Provider:    "fake",
		Model:       "fake-model",
		Description: "レビュー用",
	}}
	if err := f.service.SetSubagentPresets(t.Context(), presets); err != nil {
		t.Fatalf("SetSubagentPresets が失敗しました: %v", err)
	}

	// 次のターンで Open し直すと、DB の更新済みスナップショットが読まれる。
	reopened, err := f.sessions.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	snapshot := reopened.Snapshot()
	if snapshot == nil || snapshot.Subagent == nil {
		t.Fatal("スナップショットに subagent 節がありません")
	}
	if len(snapshot.Subagent.Presets) != 1 || snapshot.Subagent.Presets[0].Name != "レビュー係" {
		t.Fatalf("presets = %+v", snapshot.Subagent.Presets)
	}
	if snapshot.Subagent.Presets[0].Description != "レビュー用" {
		t.Errorf("description = %q", snapshot.Subagent.Presets[0].Description)
	}
	// enabled など他の subagent キーは保持される。
	if !snapshot.Subagent.IsEnabled() {
		t.Errorf("enabled = false に変わりました")
	}

	// そのセッションの実行設定（ツール説明と preset 解決に使う）にも新しい一覧が入る。
	cfg := f.service.Config().ForSession(snapshot)
	if len(cfg.Subagent.Presets) != 1 || cfg.Subagent.Presets[0].Name != "レビュー係" {
		t.Errorf("ForSession 後の presets = %+v", cfg.Subagent.Presets)
	}

	// 空へ更新すると一覧も空になる。
	if err := f.service.SetSubagentPresets(t.Context(), nil); err != nil {
		t.Fatalf("SetSubagentPresets が失敗しました: %v", err)
	}
	reopened, err = f.sessions.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if got := reopened.Snapshot(); got == nil || got.Subagent == nil || len(got.Subagent.Presets) != 0 {
		t.Errorf("空更新後の presets = %+v", got)
	}
}
