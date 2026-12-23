package chat

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"testing"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/tool"
)

// pinnedFakeTool は always_public 解決用の偽 MCP ツール。
type pinnedFakeTool struct {
	name        string
	description string
	parameters  string
	origin      tool.Origin
}

// Definition はツール定義を返す。
func (p pinnedFakeTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        p.name,
		Description: p.description,
		Parameters:  json.RawMessage(p.parameters),
	}
}

// Origin は MCP の由来を返す。
func (p pinnedFakeTool) Origin() tool.Origin { return p.origin }

// Execute は使わない。
func (p pinnedFakeTool) Execute(context.Context, json.RawMessage, tool.ExecContext) (tool.Outcome, error) {
	return tool.Outcome{}, nil
}

// TestResolvePinnedTools は always_public の解決と欠落の警告対象を固定する（R-TS-10）。
func TestResolvePinnedTools(t *testing.T) {
	mcp := pinnedFakeTool{
		name:        "mcp__docs__search_code",
		description: "Search the docs",
		parameters:  `{"type":"object","properties":{"q":{"type":"string"}}}`,
		origin: tool.Origin{MCP: &tool.MCPOrigin{
			Server: "docs", Transport: "http", Tool: "search_code",
		}},
	}
	pinned, missing := resolvePinnedTools(
		[]tool.Tool{mcp},
		[]string{"mcp__docs__search_code", "mcp__docs__missing"},
	)

	want := []string{"mcp__docs__missing"}
	if !slices.Equal(missing, want) {
		t.Fatalf("missing = %v, want %v", missing, want)
	}
	if len(pinned) != 1 {
		t.Fatalf("pinned = %+v, want 1 件", pinned)
	}
	item := pinned[0]
	if item.Name != "mcp__docs__search_code" || item.Description != "Search the docs" {
		t.Errorf("pinned = %+v", item)
	}
	if item.Origin != (config.PinnedOrigin{Server: "docs", Transport: "http", Tool: "search_code"}) {
		t.Errorf("pinned.origin = %+v", item.Origin)
	}
	// 定義は写しを取り、ツール側のスキーマを共有しない。
	if string(item.Parameters) != mcp.parameters {
		t.Errorf("pinned.parameters = %s", item.Parameters)
	}
}

// TestPinAlwaysPublicResolvesOnce は解決を 1 回だけ行い、2 ターン目以降は
// スナップショットを書き換えないことを固定する（P2-4）。
func TestPinAlwaysPublicResolvesOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	// MCP が無い状態で存在しない名前だけを指定し、解決結果 0 件でも解決済みにする。
	cfg.Tools = config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			MaxResults:           config.DefaultToolsSearchMaxResults,
			DetailSchemaMaxChars: config.DefaultToolsSearchDetailSchemaMaxChars,
			AlwaysPublic:         []string{"mcp__docs__missing"},
		},
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	manager, err := session.NewManager(cfg, repository.New(database), logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	sess, err := manager.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	service := &Service{cfg: cfg, logger: logger}

	first := service.pinAlwaysPublic(t.Context(), sess, cfg)
	if !first.Tools.Search.PinnedResolved {
		t.Fatal("1 回目の解決で pinned_resolved が立ちません")
	}
	loaded := sess.Snapshot()
	if loaded == nil {
		t.Fatal("スナップショットがありません")
	}
	if !loaded.Tools.Search.PinnedResolved {
		t.Fatal("pinned_resolved がスナップショットへ保存されていません")
	}
	if len(loaded.Tools.Search.Pinned) != 0 {
		t.Fatalf("pinned = %+v, want 空（解決できる名前が無い）", loaded.Tools.Search.Pinned)
	}
	// DB へ永続化されている（再 Open でも同じ解決結果が戻る）。
	reopened, err := manager.Open(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	if got := reopened.Snapshot(); got == nil || !got.Tools.Search.PinnedResolved {
		t.Errorf("再オープン後の pinned_resolved = %+v", got)
	}

	before, err := config.MarshalSnapshot(sess.Snapshot())
	if err != nil {
		t.Fatalf("MarshalSnapshot が失敗しました: %v", err)
	}
	second := service.pinAlwaysPublic(t.Context(), sess, first)
	after, err := config.MarshalSnapshot(sess.Snapshot())
	if err != nil {
		t.Fatalf("MarshalSnapshot が失敗しました: %v", err)
	}
	if !second.Tools.Search.PinnedResolved {
		t.Fatal("2 回目の解決済みフラグが失われました")
	}
	// 2 回目は保存済みのスナップショットを書き換えない。
	if before != after {
		t.Fatal("2 回目にスナップショットを書き換えています")
	}
}

// TestPinAlwaysPublicKeepsExistingPinned は、固定定義が既にあるセッションでは
// 現在の MCP 定義で上書きしないことを固定する（D-TS-11 / R-TS-11）。
func TestPinAlwaysPublicKeepsExistingPinned(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	// PinnedResolved 追加前に作られたセッションを想定し、pinned だけを持つ。
	cfg.Tools = config.ToolsConfig{
		Search: config.ToolsSearchConfig{
			MaxResults:           config.DefaultToolsSearchMaxResults,
			DetailSchemaMaxChars: config.DefaultToolsSearchDetailSchemaMaxChars,
			AlwaysPublic:         []string{"mcp__docs__search_code"},
			Pinned: []config.PinnedTool{{
				Name:        "mcp__docs__search_code",
				Description: "old definition",
				Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
				Origin:      config.PinnedOrigin{Server: "docs", Transport: "http", Tool: "search_code"},
			}},
		},
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	manager, err := session.NewManager(cfg, repository.New(database), logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	sess, err := manager.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	service := &Service{cfg: cfg, logger: logger}

	got := service.pinAlwaysPublic(t.Context(), sess, cfg)
	if len(got.Tools.Search.Pinned) != 1 || got.Tools.Search.Pinned[0].Description != "old definition" {
		t.Fatalf("pinned = %+v, want 既存の固定定義のまま", got.Tools.Search.Pinned)
	}
	loaded := sess.Snapshot()
	if loaded == nil {
		t.Fatal("スナップショットがありません")
	}
	if loaded.Tools.Search.PinnedResolved {
		t.Fatal("既存の固定定義があるセッションで再解決しています")
	}
}
