package config_test

import (
	"encoding/json"
	"slices"
	"testing"

	"freeman/internal/config"
)

// TestSnapshotToolsRoundTrip は Snapshot.Tools の保存・復元を確認する（A-TS-15）。
func TestSnapshotToolsRoundTrip(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Tools = config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			MaxResults:           12,
			DetailSchemaMaxChars: 1000,
			AlwaysPublic:         []string{"mcp__chrome__take_snapshot"},
		},
	}
	snapshot := cfg.Snapshot()

	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	loaded, err := config.ParseSnapshot(string(data))
	if err != nil {
		t.Fatalf("ParseSnapshot が失敗しました: %v", err)
	}
	if loaded.Tools.Search.MaxResults != 12 || loaded.Tools.Search.DetailSchemaMaxChars != 1000 {
		t.Errorf("tools.search が一致しません: %+v", loaded.Tools.Search)
	}
	if want := []string{"mcp__chrome__take_snapshot"}; !slices.Equal(loaded.Tools.Search.AlwaysPublic, want) {
		t.Errorf("always_public = %v, want %v", loaded.Tools.Search.AlwaysPublic, want)
	}

	// 復元したスナップショットは実行用の設定へ反映される（R-TS-11）。
	effective := cfg.ForSession(loaded)
	if !slices.Equal(effective.Tools.Search.AlwaysPublic, loaded.Tools.Search.AlwaysPublic) {
		t.Errorf("ForSession の always_public = %v", effective.Tools.Search.AlwaysPublic)
	}
}

// TestSnapshotToolsCopiesAlwaysPublic は always_public を共有しないことを確認する。
func TestSnapshotToolsCopiesAlwaysPublic(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Tools.Search.AlwaysPublic = []string{"bash"}

	snapshot := cfg.Snapshot()
	snapshot.Tools.Search.AlwaysPublic[0] = "changed"
	if got := cfg.Tools.Search.AlwaysPublic[0]; got != "bash" {
		t.Errorf("スナップショットと設定が同じスライスを共有しています: %q", got)
	}
}

// TestForSessionUsesCurrentToolsForLegacySnapshot は tools 節の無い既存セッションで
// 現在の設定が使われることを確認する（A-TS-15）。
func TestForSessionUsesCurrentToolsForLegacySnapshot(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Tools.Search.AlwaysPublic = []string{"bash"}

	// tools 節を持たない既存のセッション設定。
	snapshot := cfg.Snapshot()
	snapshot.Tools = config.ToolsConfig{}

	effective := cfg.ForSession(&snapshot)
	if !slices.Equal(effective.Tools.Search.AlwaysPublic, []string{"bash"}) {
		t.Errorf("always_public = %v, want 現在の設定", effective.Tools.Search.AlwaysPublic)
	}

	// 読み込んだ既存セッション（tools 節なし）でも同じ結果になる。
	data, err := json.Marshal(config.Snapshot{DefaultProvider: snapshot.DefaultProvider})
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	loaded, err := config.ParseSnapshot(string(data))
	if err != nil {
		t.Fatalf("ParseSnapshot が失敗しました: %v", err)
	}
	if got := cfg.ForSession(loaded).Tools.Search.AlwaysPublic; !slices.Equal(got, []string{"bash"}) {
		t.Errorf("always_public = %v, want 現在の設定", got)
	}
}
