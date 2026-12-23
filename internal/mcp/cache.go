package mcp

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	freemandb "freeman/internal/db"
)

// cacheVersion は tools.json の書式の版（§12.9）。
//
// キャッシュは起動時のツール定義の唯一の情報源であるため、書式は後方互換に保つ。
const cacheVersion = 1

// キャッシュの権限と一時ファイルの接尾辞。
const (
	cacheFileMode       fs.FileMode = 0o600
	cacheDirMode        fs.FileMode = 0o700
	cacheTempSuffix                 = ".tmp*"
	fetchedAtTimeFormat             = time.RFC3339
)

// cacheFile は tools.json の内容。
type cacheFile struct {
	Version int                    `json:"version"`
	Servers map[string]cacheServer `json:"servers"`
}

// cacheServer はサーバ 1 台分のキャッシュ。
type cacheServer struct {
	FetchedAt       string          `json:"fetched_at"`
	ConfigSHA256    string          `json:"config_sha256"`
	ProtocolVersion string          `json:"protocol_version,omitempty"`
	ServerInfo      cacheServerInfo `json:"server_info"`
	Tools           []cacheTool     `json:"tools"`
}

// cacheServerInfo は initialize で返ったサーバ名と版。
type cacheServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// cacheTool は tools/list が返したツール 1 件。キャッシュには全件を保存する。
type cacheTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// newCacheFile は空のキャッシュを返す。
func newCacheFile() *cacheFile {
	return &cacheFile{Version: cacheVersion, Servers: map[string]cacheServer{}}
}

// readCache は tools.json を読む。ファイルが無ければ空のキャッシュを返す。
//
// version 不一致・JSON 破損・読み込み失敗はエラーとして返し、呼び出し側が警告を出して
// 空のキャッシュで続行する（R-MCP-10）。
func readCache(path string) (*cacheFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newCacheFile(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("MCP のキャッシュを読み込めませんでした: %s: %w", path, err)
	}
	var cache cacheFile
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, fmt.Errorf("MCP のキャッシュを解析できませんでした: %s: %w", path, err)
	}
	if cache.Version != cacheVersion {
		return nil, fmt.Errorf("MCP のキャッシュの version が未対応です: %s: %d", path, cache.Version)
	}
	if cache.Servers == nil {
		cache.Servers = map[string]cacheServer{}
	}
	return &cache, nil
}

// writeCache は tools.json を 0600・原子的に書き込む（§12.9）。
//
// ツールは名前昇順で保存し、同じ内容からは同じファイルになるようにする（A46）。
func writeCache(path string, cache *cacheFile) error {
	cache.Version = cacheVersion
	for name, server := range cache.Servers {
		sorted := make([]cacheTool, len(server.Tools))
		copy(sorted, server.Tools)
		slices.SortFunc(sorted, func(a, b cacheTool) int { return cmp.Compare(a.Name, b.Name) })
		server.Tools = sorted
		cache.Servers[name] = server
	}
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return fmt.Errorf("MCP のキャッシュの JSON 変換に失敗しました: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, cacheDirMode); err != nil {
		return fmt.Errorf("MCP のキャッシュのディレクトリを作成できませんでした: %s: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, filepath.Base(path)+cacheTempSuffix)
	if err != nil {
		return fmt.Errorf("MCP のキャッシュの一時ファイルを作成できませんでした: %s: %w", dir, err)
	}
	tempPath := temp.Name()
	defer func() {
		// 置き換え後の削除は失敗するだけなので無視する。
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(cacheFileMode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("MCP のキャッシュの権限を設定できませんでした: %s: %w", tempPath, err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("MCP のキャッシュの書き込みに失敗しました: %s: %w", tempPath, err)
	}
	// rename 前に書き込みを確定し、クラッシュで空の tools.json が残らないようにする。
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("MCP のキャッシュの同期に失敗しました: %s: %w", tempPath, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("MCP のキャッシュのクローズに失敗しました: %s: %w", tempPath, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("MCP のキャッシュの置き換えに失敗しました: %s: %w", path, err)
	}
	return nil
}

// readCacheDB は SQLite の mcp_cache_* テーブルからキャッシュを読む。
//
// 行が無ければ空のキャッシュを返す。ツール 0 件のサーバも行として返し、
// ツールは (server, tool_name) 昇順で並べる。
func readCacheDB(ctx context.Context, db *sql.DB) (*cacheFile, error) {
	cache := newCacheFile()

	rows, err := db.QueryContext(ctx,
		`SELECT server, fetched_at, config_sha256, protocol_version, server_name, server_version
		 FROM mcp_cache_servers ORDER BY server`)
	if err != nil {
		return nil, fmt.Errorf("MCP のキャッシュ(DB)を読み込めませんでした: %w", err)
	}
	type serverRow struct {
		server string
		entry  cacheServer
	}
	var serverRows []serverRow
	for rows.Next() {
		var row serverRow
		var protocolVersion, serverName, serverVersion sql.NullString
		if err := rows.Scan(&row.server, &row.entry.FetchedAt, &row.entry.ConfigSHA256,
			&protocolVersion, &serverName, &serverVersion); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("MCP のキャッシュ(DB)を読み込めませんでした: %w", err)
		}
		row.entry.ProtocolVersion = protocolVersion.String
		row.entry.ServerInfo = cacheServerInfo{Name: serverName.String, Version: serverVersion.String}
		row.entry.Tools = []cacheTool{}
		serverRows = append(serverRows, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("MCP のキャッシュ(DB)を読み込めませんでした: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("MCP のキャッシュ(DB)を読み込めませんでした: %w", err)
	}
	for _, row := range serverRows {
		cache.Servers[row.server] = row.entry
	}

	toolRows, err := db.QueryContext(ctx,
		`SELECT server, tool_name, description, input_schema
		 FROM mcp_cache_tools ORDER BY server, tool_name`)
	if err != nil {
		return nil, fmt.Errorf("MCP のキャッシュ(DB)のツールを読み込めませんでした: %w", err)
	}
	defer func() { _ = toolRows.Close() }()
	for toolRows.Next() {
		var serverName string
		var item cacheTool
		var description, inputSchema sql.NullString
		if err := toolRows.Scan(&serverName, &item.Name, &description, &inputSchema); err != nil {
			return nil, fmt.Errorf("MCP のキャッシュ(DB)のツールを読み込めませんでした: %w", err)
		}
		item.Description = description.String
		if inputSchema.Valid && inputSchema.String != "" {
			item.InputSchema = json.RawMessage(inputSchema.String)
		}
		entry, ok := cache.Servers[serverName]
		if !ok {
			continue
		}
		entry.Tools = append(entry.Tools, item)
		cache.Servers[serverName] = entry
	}
	if err := toolRows.Err(); err != nil {
		return nil, fmt.Errorf("MCP のキャッシュ(DB)のツールを読み込めませんでした: %w", err)
	}
	return cache, nil
}

// writeCacheDB は SQLite の mcp_cache_* テーブルを 1 トランザクションで全置換する。
//
// ツールは名前昇順で保存する。servers が nil でも空として扱う。
func writeCacheDB(ctx context.Context, db *sql.DB, cache *cacheFile) error {
	if cache == nil {
		cache = newCacheFile()
	}
	return freemandb.WithTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_cache_tools"); err != nil {
			return fmt.Errorf("MCP のキャッシュ(DB)を削除できませんでした: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_cache_servers"); err != nil {
			return fmt.Errorf("MCP のキャッシュ(DB)を削除できませんでした: %w", err)
		}
		// サーバを名前昇順に挿入し、ツールも名前昇順に並べてから保存する。
		serverNames := make([]string, 0, len(cache.Servers))
		for name := range cache.Servers {
			serverNames = append(serverNames, name)
		}
		slices.Sort(serverNames)
		for _, serverName := range serverNames {
			entry := cache.Servers[serverName]
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO mcp_cache_servers
				 (server, fetched_at, config_sha256, protocol_version, server_name, server_version)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				serverName, formatFetchedAt(entry.FetchedAt), entry.ConfigSHA256,
				nullableString(entry.ProtocolVersion), entry.ServerInfo.Name, entry.ServerInfo.Version); err != nil {
				return fmt.Errorf("MCP のキャッシュ(DB)にサーバ %s を保存できませんでした: %w", serverName, err)
			}
			tools := make([]cacheTool, len(entry.Tools))
			copy(tools, entry.Tools)
			slices.SortFunc(tools, func(a, b cacheTool) int { return cmp.Compare(a.Name, b.Name) })
			for _, item := range tools {
				var inputSchema any
				if len(item.InputSchema) > 0 {
					inputSchema = string(item.InputSchema)
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO mcp_cache_tools (server, tool_name, description, input_schema)
					 VALUES (?, ?, ?, ?)`,
					serverName, item.Name, nullableString(item.Description), inputSchema); err != nil {
					return fmt.Errorf("MCP のキャッシュ(DB)にツール %s/%s を保存できませんでした: %w",
						serverName, item.Name, err)
				}
			}
		}
		return nil
	})
}

// formatFetchedAt は FetchedAt 文字列を DB 保存用の UTC ミリ秒形式へ変換する。
//
// すでにその形式の日時はそのままになり、解析できない文字列は往復のためそのまま返す。
func formatFetchedAt(value string) string {
	if value == "" {
		return value
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return freemandb.FormatTime(parsed)
}

// nullableString は空文字列を NULL へ変換する。
func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// cacheTools は tools/list の結果をキャッシュの書式へ変換する。
func cacheTools(tools []toolInfo) []cacheTool {
	cached := make([]cacheTool, 0, len(tools))
	for _, item := range tools {
		cached = append(cached, cacheTool(item))
	}
	slices.SortFunc(cached, func(a, b cacheTool) int { return cmp.Compare(a.Name, b.Name) })
	return cached
}

// sameToolNames は 2 つのツール一覧の名前が一致するかを返す。
func sameToolNames(a, b []cacheTool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
	}
	return true
}
