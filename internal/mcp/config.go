// Package mcp は MCP（Model Context Protocol）サーバの設定・キャッシュ・遅延接続を担う（§12）。
//
// このパッケージだけが SDK（github.com/modelcontextprotocol/go-sdk）を import する。
// tool / agent / provider は MCP を知らない。起動時はキャッシュを読むだけで外部へは
// 接続せず（A41）、接続は「初回のツール呼び出し」と「/options の最新の状態に更新」の
// 2 契機だけに限定する（D-MCP-2）。
package mcp

import (
	"maps"
	"slices"
	"time"

	"freeman/internal/config"
)

// Server は検証済みの MCP サーバ定義。起動時のスナップショットとして保持する。
type Server struct {
	// Name は mcp.servers のキー。
	Name string
	// Transport は "stdio" または "http"。
	Transport string
	// Command / Args は stdio の実行コマンド。
	Command string
	Args    []string
	// Env は子プロセスへ追加する環境変数。値の "${VAR}" は接続時に展開する。
	Env map[string]string
	// Cwd は stdio の作業ディレクトリ。空なら Freeman の起動 cwd（D-MCP-4）。
	Cwd string
	// URL は http のエンドポイント。
	URL string
	// Headers は http のリクエストヘッダ。値の "${VAR}" は接続時に展開する。
	Headers map[string]string
	// ToolPrefix はツール名の <prefix>。未設定ならサーバ名が入る。
	ToolPrefix string
	// CallTimeout は tools/call 1 回のタイムアウト。
	CallTimeout time.Duration
	// DebugLog はサーバの stderr を debug ログへ流すかどうか。
	DebugLog bool

	// fingerprint は接続条件の指紋（config_sha256）。キャッシュとの比較に使う。
	fingerprint string
}

// settings は MCP 設定のスナップショット。
type settings struct {
	// timeout は initialize と tools/list のタイムアウト。
	timeout time.Duration
	// maxTools は全サーバ合計で公開するツール数の上限。
	maxTools int
	// maxMessageBytes は受信上限（1 フレーム / 1 SSE イベント / HTTP の JSON 応答本文）。
	// SDK のトランスポートへは接続時に渡すため、既存の接続には次の接続から効く（D-MCP-6）。
	maxMessageBytes int
	// disableStandaloneSSE は単独 SSE ストリームを張らないかどうか（D-MCP-10）。既定は true。
	disableStandaloneSSE bool
	// servers は有効なサーバだけを名前昇順で持つ。
	servers []Server
}

// newSettings は設定からスナップショットを作る。無効なサーバは含めない。
func newSettings(cfg *config.Config) settings {
	if cfg == nil {
		return settings{}
	}
	servers := make([]Server, 0, len(cfg.MCP.Servers))
	for _, name := range slices.Sorted(maps.Keys(cfg.MCP.Servers)) {
		item := cfg.MCP.Servers[name]
		if !item.IsEnabled() {
			continue
		}
		prefix := item.ToolPrefix
		if prefix == "" {
			prefix = name
		}
		servers = append(servers, Server{
			Name:        name,
			Transport:   item.Transport,
			Command:     item.Command,
			Args:        slices.Clone(item.Args),
			Env:         maps.Clone(item.Env),
			Cwd:         item.Cwd,
			URL:         item.URL,
			Headers:     maps.Clone(item.Headers),
			ToolPrefix:  prefix,
			CallTimeout: time.Duration(item.CallTimeoutMS) * time.Millisecond,
			DebugLog:    item.DebugLog,
			fingerprint: item.ConfigSHA256(),
		})
	}
	return settings{
		timeout:              time.Duration(cfg.MCP.TimeoutMS) * time.Millisecond,
		maxTools:             cfg.MCP.MaxTools,
		maxMessageBytes:      cfg.MCP.MaxMessageBytes,
		disableStandaloneSSE: cfg.MCP.DisableStandaloneSSE,
		servers:              servers,
	}
}
