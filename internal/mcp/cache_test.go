package mcp

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/config"
	freemandb "freeman/internal/db"
	"freeman/internal/testutil"
)

// TestCacheRoundTrip は tools.json の往復と書式を固定する（§12.9）。
func TestCacheRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	cache := newCacheFile()
	cache.Servers["github"] = cacheServer{
		FetchedAt:       "2026-02-01T12:00:00Z",
		ConfigSHA256:    "abc123",
		ProtocolVersion: "2025-06-18",
		ServerInfo:      cacheServerInfo{Name: "github-mcp", Version: "1.2.3"},
		Tools: []cacheTool{
			{Name: "search_code", Description: "検索", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "get_file"},
		},
	}
	if err := writeCache(path, cache); err != nil {
		t.Fatalf("writeCache が失敗しました: %v", err)
	}

	testutil.AssertFileMode(t, path, 0o600)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	for _, want := range []string{`"version": 1`, `"config_sha256"`, `"protocol_version"`, `"server_info"`, `"input_schema"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("tools.json に %s がありません: %s", want, data)
		}
	}
	// ツールは名前昇順で保存する（A46）。
	if strings.Index(string(data), `"get_file"`) > strings.Index(string(data), `"search_code"`) {
		t.Errorf("ツールが名前昇順で保存されていません: %s", data)
	}

	loaded, err := readCache(path)
	if err != nil {
		t.Fatalf("readCache が失敗しました: %v", err)
	}
	if loaded.Version != cacheVersion {
		t.Errorf("version = %d, want %d", loaded.Version, cacheVersion)
	}
	server := loaded.Servers["github"]
	if server.Tools[0].Name != "get_file" || len(server.Tools) != 2 {
		t.Errorf("ツールが往復していません: %+v", server.Tools)
	}
	if server.ServerInfo.Name != "github-mcp" || server.ProtocolVersion != "2025-06-18" {
		t.Errorf("サーバ情報が往復していません: %+v", server)
	}
}

// TestCacheWriteIsAtomic は一時ファイルが残らないことを固定する（R-MCP-10）。
func TestCacheWriteIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	if err := writeCache(path, newCacheFile()); err != nil {
		t.Fatalf("writeCache が失敗しました: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("キャッシュのディレクトリを読めませんでした: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("ディレクトリの中身 = %v, want %s だけ", names, filepath.Base(path))
	}
}

// TestReadCacheMissing はキャッシュが無い場合に空のキャッシュを返すことを固定する。
func TestReadCacheMissing(t *testing.T) {
	cache, err := readCache(filepath.Join(t.TempDir(), "tools.json"))
	if err != nil {
		t.Fatalf("readCache が失敗しました: %v", err)
	}
	if len(cache.Servers) != 0 {
		t.Errorf("キャッシュが空ではありません: %+v", cache)
	}
}

// TestReadCacheBroken は破損・version 不一致を警告して無視できることを固定する（R-MCP-10）。
func TestReadCacheBroken(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "JSON 破損", body: "{"},
		{name: "version 不一致", body: `{"version": 2, "servers": {}}`},
		{name: "version 無し", body: `{"servers": {}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tools.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatalf("キャッシュの作成に失敗しました: %v", err)
			}
			if _, err := readCache(path); err == nil {
				t.Fatal("破損したキャッシュがエラーになりませんでした")
			}
		})
	}
}

// openCacheTestDB は一時 DB を開きマイグレーションを適用する。
func openCacheTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := freemandb.Open(filepath.Join(t.TempDir(), "freeman.sqlite"))
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := freemandb.Migrate(t.Context(), database); err != nil {
		t.Fatalf("Migrate が失敗しました: %v", err)
	}
	return database
}

// TestCacheDBRoundTrip は writeCacheDB→readCacheDB の往復とツール順を固定する。
func TestCacheDBRoundTrip(t *testing.T) {
	database := openCacheTestDB(t)
	ctx := t.Context()

	// 行が無ければ空のキャッシュを返す。
	empty, err := readCacheDB(ctx, database)
	if err != nil {
		t.Fatalf("readCacheDB が失敗しました: %v", err)
	}
	if len(empty.Servers) != 0 {
		t.Fatalf("空の DB なのにキャッシュがあります: %+v", empty.Servers)
	}

	cache := newCacheFile()
	cache.Servers["github"] = cacheServer{
		FetchedAt:       "2026-02-01T12:00:00.000Z",
		ConfigSHA256:    "abc123",
		ProtocolVersion: "2025-06-18",
		ServerInfo:      cacheServerInfo{Name: "github-mcp", Version: "1.2.3"},
		Tools: []cacheTool{
			{Name: "search_code", Description: "検索", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "get_file"},
		},
	}
	// ツール 0 件のサーバも行として残る。
	cache.Servers["empty"] = cacheServer{
		FetchedAt:    "2026-02-01T12:00:00.000Z",
		ConfigSHA256: "def456",
		Tools:        []cacheTool{},
	}
	if err := writeCacheDB(ctx, database, cache); err != nil {
		t.Fatalf("writeCacheDB が失敗しました: %v", err)
	}

	loaded, err := readCacheDB(ctx, database)
	if err != nil {
		t.Fatalf("readCacheDB が失敗しました: %v", err)
	}
	server, ok := loaded.Servers["github"]
	if !ok {
		t.Fatalf("github が往復していません: %+v", loaded.Servers)
	}
	// ツールは名前昇順で返る（A46）。
	if len(server.Tools) != 2 || server.Tools[0].Name != "get_file" || server.Tools[1].Name != "search_code" {
		t.Errorf("ツールが名前昇順で往復していません: %+v", server.Tools)
	}
	if server.FetchedAt != "2026-02-01T12:00:00.000Z" || server.ConfigSHA256 != "abc123" ||
		server.ProtocolVersion != "2025-06-18" ||
		server.ServerInfo.Name != "github-mcp" || server.ServerInfo.Version != "1.2.3" {
		t.Errorf("サーバ情報が往復していません: %+v", server)
	}
	if len(server.Tools) == 2 && string(server.Tools[1].InputSchema) != `{"type":"object"}` {
		t.Errorf("input_schema が往復していません: %s", server.Tools[1].InputSchema)
	}
	emptyServer, ok := loaded.Servers["empty"]
	if !ok || len(emptyServer.Tools) != 0 || emptyServer.ConfigSHA256 != "def456" {
		t.Errorf("ツール 0 件のサーバが往復していません: %+v", loaded.Servers["empty"])
	}

	// 全置換される（旧サーバは残らない）。
	if err := writeCacheDB(ctx, database, newCacheFile()); err != nil {
		t.Fatalf("writeCacheDB(空) が失敗しました: %v", err)
	}
	loaded, err = readCacheDB(ctx, database)
	if err != nil {
		t.Fatalf("readCacheDB が失敗しました: %v", err)
	}
	if len(loaded.Servers) != 0 {
		t.Errorf("全置換後に旧キャッシュが残っています: %+v", loaded.Servers)
	}
}

// TestCacheDBServerDeleteCascades はサーバ削除でツールが CASCADE することを固定する。
func TestCacheDBServerDeleteCascades(t *testing.T) {
	database := openCacheTestDB(t)
	ctx := t.Context()

	cache := newCacheFile()
	cache.Servers["github"] = cacheServer{
		FetchedAt:    "2026-02-01T12:00:00Z",
		ConfigSHA256: "abc123",
		Tools:        []cacheTool{{Name: "get_file"}, {Name: "search_code"}},
	}
	if err := writeCacheDB(ctx, database, cache); err != nil {
		t.Fatalf("writeCacheDB が失敗しました: %v", err)
	}
	if _, err := database.ExecContext(ctx, "DELETE FROM mcp_cache_servers WHERE server = 'github'"); err != nil {
		t.Fatalf("サーバの削除に失敗しました: %v", err)
	}
	var tools int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_cache_tools").Scan(&tools); err != nil {
		t.Fatalf("ツール件数の取得に失敗しました: %v", err)
	}
	if tools != 0 {
		t.Errorf("ON DELETE CASCADE が効いていません: tools = %d", tools)
	}
}

// TestLoadWithDBUsesCache は NewWithDB の Load が DB からツール定義を作ることを固定する。
func TestLoadWithDBUsesCache(t *testing.T) {
	database := openCacheTestDB(t)
	ctx := t.Context()

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	})
	cache := newCacheFile()
	cache.Servers["docs"] = cachedServer(cfg, "docs", "search_code", "read.page")
	if err := writeCacheDB(ctx, database, cache); err != nil {
		t.Fatalf("writeCacheDB が失敗しました: %v", err)
	}

	manager := NewWithDB(cfg, discardLogger(), database)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	want := []string{"mcp__docs__read_page", "mcp__docs__search_code"}
	got := definitionNames(manager)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ツール定義 = %v, want %v", got, want)
	}
	if manager.states["docs"].state != StateCached {
		t.Errorf("状態 = %s, want %s", manager.states["docs"].state, StateCached)
	}
}

// TestRefreshWithDBUsesAppConfig は DB 版 Refresh が config テーブルの有効フラグを
// 新しいスナップショットへ反映し、キャッシュを DB へ書くことを固定する。
func TestRefreshWithDBUsesAppConfig(t *testing.T) {
	database := openCacheTestDB(t)
	ctx := t.Context()

	server := newHTTPTestServer(t, nil, "search_code")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)

	// config テーブル側だけサーバを無効にしておく。
	if _, err := database.ExecContext(ctx,
		"INSERT INTO config (key, value, updated_at) VALUES (?, ?, ?)",
		config.KeyMCPServerEnabledPrefix+"docs", "0", "2026-02-01T12:00:00.000Z"); err != nil {
		t.Fatalf("config の投入に失敗しました: %v", err)
	}

	manager := NewWithDB(cfg, discardLogger(), database)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(ctx); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	// 無効化が効いていれば docs はスナップショットから外れ、ツールは作られない。
	if got := definitionNames(manager); len(got) != 0 {
		t.Fatalf("Refresh 後のツール定義 = %v, want 空", got)
	}
	if statuses := manager.Statuses(); len(statuses) != 0 {
		t.Fatalf("Refresh 後の Statuses = %+v, want 空", statuses)
	}
	// サーバが config.json から消えた扱いになるため、DB キャッシュも空になる。
	loaded, err := readCacheDB(ctx, database)
	if err != nil {
		t.Fatalf("readCacheDB が失敗しました: %v", err)
	}
	if len(loaded.Servers) != 0 {
		t.Errorf("DB キャッシュに旧サーバが残っています: %+v", loaded.Servers)
	}
}

// TestCacheToolsSorts は tools/list の結果を名前昇順に揃えることを固定する。
func TestCacheToolsSorts(t *testing.T) {
	cached := cacheTools([]toolInfo{
		{Name: "b", Description: "2"},
		{Name: "a", Description: "1"},
	})
	if cached[0].Name != "a" || cached[1].Name != "b" {
		t.Fatalf("並び = %v, want a, b", cached)
	}
	if sameToolNames(cached, []cacheTool{{Name: "a"}, {Name: "b"}}) != true {
		t.Error("同じ名前の一覧が一致扱いになりません")
	}
	if sameToolNames(cached, []cacheTool{{Name: "a"}}) {
		t.Error("件数が違う一覧が一致扱いになりました")
	}
}

// TestRefreshReadsStartupHomeNotEnv は --home 起動時に FREEMAN_HOME と保存先が
// 食い違っても起動時の保存先を読むことを固定する。
func TestRefreshReadsStartupHomeNotEnv(t *testing.T) {
	database := openCacheTestDB(t)
	ctx := t.Context()
	server := newHTTPTestServer(t, nil, "echo")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)
	// 起動後に環境変数が別ディレクトリを向いた状態を再現する。
	t.Setenv(config.EnvHome, t.TempDir())

	manager := NewWithDB(cfg, discardLogger(), database)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(ctx); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	if got := definitionNames(manager); len(got) != 1 {
		t.Fatalf("Refresh 後のツール定義 = %v, want 1 件", got)
	}
}
