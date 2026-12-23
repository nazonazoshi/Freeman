package session_test

import (
	"reflect"
	"testing"

	"freeman/internal/config"
)

// TestRefreshSubagentPresetsUpdatesExistingSessions は既存セッションのスナップショットの
// プリセット一覧だけが更新され、他の設定は保持されることを確認する（R-SUB-22）。
func TestRefreshSubagentPresetsUpdatesExistingSessions(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()

	before, err := f.manager.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	beforeSnapshot := before.Snapshot()

	presets := []config.SubagentPreset{{
		Name:        "レビュー係",
		Provider:    "openrouter",
		Model:       "preset-model",
		Description: "レビュー用",
	}}
	if err := f.manager.RefreshSubagentPresets(t.Context(), presets); err != nil {
		t.Fatalf("RefreshSubagentPresets が失敗しました: %v", err)
	}

	reopened, err := f.manager.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	got := reopened.Snapshot()
	if got == nil || got.Subagent == nil {
		t.Fatal("スナップショットに subagent 節がありません")
	}
	if len(got.Subagent.Presets) != 1 || got.Subagent.Presets[0].Name != "レビュー係" {
		t.Fatalf("presets = %+v", got.Subagent.Presets)
	}
	if got.Subagent.Presets[0].Description != "レビュー用" {
		t.Errorf("description = %q", got.Subagent.Presets[0].Description)
	}
	if !got.Subagent.IsEnabled() {
		t.Errorf("enabled = false に変わりました")
	}

	// プリセット一覧以外は更新前と同じ（tools / agent / limits / providers / default_provider）。
	want := beforeSnapshot.Clone()
	want.Subagent.Presets = got.Subagent.Presets
	if !reflect.DeepEqual(got, want) {
		t.Errorf("プリセット以外の設定が変わりました:\n got = %+v\nwant = %+v", got, want)
	}

	// 空へ更新すると一覧も空になる。
	if err := f.manager.RefreshSubagentPresets(t.Context(), nil); err != nil {
		t.Fatalf("RefreshSubagentPresets が失敗しました: %v", err)
	}
	reopened, err = f.manager.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if got := reopened.Snapshot(); got == nil || got.Subagent == nil || len(got.Subagent.Presets) != 0 {
		t.Errorf("空更新後の presets = %+v", got)
	}
}

// TestRefreshSubagentPresetsSkipsSnapshotWithoutSubagent は config_snapshot に
// subagent 節が無い古いセッションを書き換えないことを確認する。
//
// ForSession が現在の設定へフォールバックするため、書き換える必要がない。
func TestRefreshSubagentPresetsSkipsSnapshotWithoutSubagent(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()

	// subagent 節の無いスナップショットへ上書きする。
	withoutSubagent, err := config.MarshalSnapshot(&config.Snapshot{
		DefaultProvider: "opencode-go",
		Agent:           config.AgentSessionConfig{ReasoningEffort: "high"},
	})
	if err != nil {
		t.Fatalf("スナップショットの変換に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.SetConfigSnapshot(t.Context(), sess.ID(), withoutSubagent); err != nil {
		t.Fatalf("スナップショットの保存に失敗しました: %v", err)
	}

	presets := []config.SubagentPreset{{
		Name:        "レビュー係",
		Provider:    "openrouter",
		Model:       "preset-model",
		Description: "レビュー用",
	}}
	if err := f.manager.RefreshSubagentPresets(t.Context(), presets); err != nil {
		t.Fatalf("RefreshSubagentPresets が失敗しました: %v", err)
	}

	data, err := f.repos.Sessions.GetConfigSnapshot(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("スナップショットの読み取りに失敗しました: %v", err)
	}
	if data != withoutSubagent {
		t.Errorf("subagent 節の無いスナップショットが書き換えられました: %s", data)
	}
}
