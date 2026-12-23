package config_test

import (
	"encoding/json"
	"slices"
	"testing"

	"freeman/internal/config"
)

// pinnedTool は固定定義の 1 件を作る。
func pinnedTool(name, description string) config.PinnedTool {
	return config.PinnedTool{
		Name:        name,
		Description: description,
		Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		Origin: config.PinnedOrigin{
			Server: "docs", Transport: "http", Tool: "search_code",
		},
	}
}

// TestSnapshotToolsPinsRoundTrip は pinned の保存・復元を確認する（D-TS-11）。
func TestSnapshotToolsPinsRoundTrip(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Tools = config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			MaxResults:           8,
			DetailSchemaMaxChars: 4000,
			AlwaysPublic:         []string{"mcp__docs__search_code"},
			Pinned:               []config.PinnedTool{pinnedTool("mcp__docs__search_code", "検索する")},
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
	if len(loaded.Tools.Search.Pinned) != 1 {
		t.Fatalf("pinned = %+v, want 1 件", loaded.Tools.Search.Pinned)
	}
	pinned := loaded.Tools.Search.Pinned[0]
	if pinned.Name != "mcp__docs__search_code" || pinned.Description != "検索する" {
		t.Errorf("pinned = %+v", pinned)
	}
	if pinned.Origin != (config.PinnedOrigin{Server: "docs", Transport: "http", Tool: "search_code"}) {
		t.Errorf("pinned.origin = %+v", pinned.Origin)
	}
	// MarshalIndent が RawMessage を整形するため、JSON として同じ内容かを確かめる。
	var schema map[string]any
	if err := json.Unmarshal(pinned.Parameters, &schema); err != nil {
		t.Fatalf("pinned.parameters が JSON ではありません: %v: %s", err, pinned.Parameters)
	}
	if schema["type"] != "object" {
		t.Errorf("pinned.parameters = %v", schema)
	}

	// 復元したスナップショットは実行用の設定へ反映される（R-TS-11）。
	effective := cfg.ForSession(loaded)
	if len(effective.Tools.Search.Pinned) != 1 {
		t.Fatalf("ForSession の pinned = %+v", effective.Tools.Search.Pinned)
	}
}

// TestToolsPinnedIsNotZero は pinned だけでもスナップショットが使われることを確認する。
//
// Pinned が入っていれば tools 節は非ゼロで、既存セッションの現在設定への
// フォールバックは起きない（A-TS-15）。
func TestToolsPinnedIsNotZero(t *testing.T) {
	cfg := loadTestConfig(t)
	snapshot := cfg.Snapshot()
	snapshot.Tools = config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			Pinned: []config.PinnedTool{pinnedTool("mcp__docs__search_code", "検索する")},
		},
	}
	effective := cfg.ForSession(&snapshot)
	if len(effective.Tools.Search.Pinned) != 1 {
		t.Fatalf("pinned = %+v, want スナップショットの 1 件", effective.Tools.Search.Pinned)
	}
}

// TestSnapshotCopiesPinned は pinned のスライスと RawMessage を共有しないことを確認する。
func TestSnapshotCopiesPinned(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Tools.Search.Pinned = []config.PinnedTool{pinnedTool("mcp__docs__search_code", "検索する")}
	snapshot := cfg.Snapshot()

	snapshot.Tools.Search.Pinned[0].Name = "changed"
	snapshot.Tools.Search.Pinned[0].Parameters[0] = '['
	if got := cfg.Tools.Search.Pinned[0].Name; got != "mcp__docs__search_code" {
		t.Errorf("pinned のスライスを共有しています: %q", got)
	}
	if want := `{"type":"object"`; string(cfg.Tools.Search.Pinned[0].Parameters[:16]) != want {
		t.Errorf("pinned.parameters を共有しています: %s", cfg.Tools.Search.Pinned[0].Parameters)
	}
	if !slices.Equal(cfg.Tools.Search.AlwaysPublic, nil) {
		t.Errorf("always_public = %v", cfg.Tools.Search.AlwaysPublic)
	}
}
