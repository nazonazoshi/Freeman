// Package mcptest は MCP のテスト用支援（テストサーバとツール定義キャッシュの生成）を提供する。
//
// 本番コードで SDK（github.com/modelcontextprotocol/go-sdk）を import するのは
// internal/mcp だけであり、このパッケージも internal/mcp 配下のテスト専用コードである。
// アプリ本体からは import しない。
package mcptest

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer は tools/list に 1 件（search_code）返す streamable HTTP の MCP サーバを立てる。
//
// requests が非 nil なら、届いた HTTP リクエスト数を数える。
func NewServer(t *testing.T, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	server.AddTool(&sdkmcp.Tool{
		Name:        "search_code",
		Description: "テスト用の検索",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{}, nil
	})
	handler := sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Stateless: true},
	)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			requests.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// CacheServer は tools.json に書くサーバ 1 台分の内容。
type CacheServer struct {
	// ConfigSHA256 はキャッシュ生成時の設定の指紋。起動時に「キャッシュが古い」を
	// 作らないためには、現在の設定の ConfigSHA256() を渡す。別の値を渡すと stale になる。
	ConfigSHA256 string
	// Tools はツール名。
	Tools []string
}

// WriteCache はツール定義キャッシュ（tools.json）を書く。
//
// path の親ディレクトリが無ければ 0700 で作り、ファイルは 0600 で書く。
func WriteCache(t *testing.T, path string, servers map[string]CacheServer) {
	t.Helper()
	parts := make([]string, 0, len(servers))
	for name, server := range servers {
		tools := make([]string, 0, len(server.Tools))
		for _, toolName := range server.Tools {
			tools = append(tools, `{"name": `+quote(toolName)+`,
				"description": "テスト用のツール",
				"input_schema": {"type": "object"}}`)
		}
		parts = append(parts, quote(name)+`: {
			"fetched_at": "2026-02-01T12:00:00Z",
			"config_sha256": `+quote(server.ConfigSHA256)+`,
			"protocol_version": "2025-06-18",
			"server_info": {"name": `+quote(name+"-server")+`, "version": "1.0.0"},
			"tools": [`+strings.Join(tools, ",")+`]
		}`)
	}
	body := `{"version": 1, "servers": {` + strings.Join(parts, ",") + `}}`

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("キャッシュのディレクトリ作成に失敗しました: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("キャッシュの書き込みに失敗しました: %v", err)
	}
}

// WriteCacheDB はツール定義キャッシュを DB へ直接投入する（DB 版）。
//
// WriteCache と同じ CacheServer を使い、DB の全置換として書く。
// DB はマイグレーション適用済みであること。
func WriteCacheDB(t *testing.T, db *sql.DB, servers map[string]CacheServer) {
	t.Helper()
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("キャッシュ(DB)のトランザクション開始に失敗しました: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_cache_tools"); err != nil {
		t.Fatalf("キャッシュ(DB)のツール削除に失敗しました: %v", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_cache_servers"); err != nil {
		t.Fatalf("キャッシュ(DB)のサーバ削除に失敗しました: %v", err)
	}

	serverNames := make([]string, 0, len(servers))
	for name := range servers {
		serverNames = append(serverNames, name)
	}
	slices.Sort(serverNames)
	for _, name := range serverNames {
		server := servers[name]
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_cache_servers
			 (server, fetched_at, config_sha256, protocol_version, server_name, server_version)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			name, "2026-02-01T12:00:00Z", server.ConfigSHA256,
			"2025-06-18", name+"-server", "1.0.0"); err != nil {
			t.Fatalf("キャッシュ(DB)にサーバ %s を書き込めませんでした: %v", name, err)
		}
		toolNames := append([]string(nil), server.Tools...)
		slices.Sort(toolNames)
		for _, toolName := range toolNames {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO mcp_cache_tools (server, tool_name, description, input_schema)
				 VALUES (?, ?, ?, ?)`,
				name, toolName, "テスト用のツール", `{"type":"object"}`); err != nil {
				t.Fatalf("キャッシュ(DB)にツール %s/%s を書き込めませんでした: %v", name, toolName, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("キャッシュ(DB)のコミットに失敗しました: %v", err)
	}
}

// quote は JSON 文字列を作る。
func quote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("JSON 変換に失敗しました: %v", err))
	}
	return string(encoded)
}
