package session_test

import (
	"encoding/json"
	"testing"

	"freeman/internal/config"
)

// TestSetToolsConfigKeepsOtherSettings は tools 節だけを書き換えることを確認する（D-TS-11）。
func TestSetToolsConfigKeepsOtherSettings(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()

	tools := config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			MaxResults:           8,
			DetailSchemaMaxChars: 4000,
			AlwaysPublic:         []string{"mcp__docs__search_code"},
			Pinned: []config.PinnedTool{{
				Name:        "mcp__docs__search_code",
				Description: "検索する",
				Parameters:  json.RawMessage(`{"type":"object"}`),
				Origin:      config.PinnedOrigin{Server: "docs", Transport: "http", Tool: "search_code"},
			}},
		},
	}
	if err := sess.SetToolsConfig(t.Context(), tools); err != nil {
		t.Fatalf("SetToolsConfig が失敗しました: %v", err)
	}

	loaded := sess.Snapshot()
	if loaded == nil {
		t.Fatal("スナップショットがありません")
	}
	if len(loaded.Tools.Search.Pinned) != 1 {
		t.Fatalf("tools 節 = %+v", loaded.Tools)
	}
	if got := loaded.Tools.Search.Pinned[0].Name; got != "mcp__docs__search_code" {
		t.Errorf("pinned.name = %q", got)
	}

	// provider / model と他の設定は保持する。
	if sess.Provider() == "" || sess.Model() == "" {
		t.Errorf("provider / model が変わりました: %q / %q", sess.Provider(), sess.Model())
	}
	if loaded.Agent.ReasoningEffort == "" && loaded.DefaultProvider == "" {
		t.Errorf("tools 以外の設定が失われました: %+v", loaded)
	}

	// DB にも保存されている（再オープンしても同じ tools 節が戻る）。
	reopened, err := f.manager.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if got := reopened.Snapshot(); got == nil || len(got.Tools.Search.Pinned) != 1 {
		t.Errorf("再オープン後の tools 節 = %+v", got)
	}
}
