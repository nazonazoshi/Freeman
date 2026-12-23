package config

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadMCP は home の config.json を書いて読み込み、MCP 設定を取り出す。
func loadMCP(t *testing.T, body string) (*Config, error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, body, 0o600)
	fillTestConfig(t, home)
	var buf bytes.Buffer
	return Load(slog.New(slog.NewTextHandler(&buf, nil)))
}

// TestMCPDefaults は mcp 未設定時の既定値を固定する（R-MCP-1）。
func TestMCPDefaults(t *testing.T) {
	cfg, err := loadMCP(t, `{}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.MCP.TimeoutMS != DefaultMCPTimeoutMS {
		t.Errorf("mcp.timeout_ms = %d, want %d", cfg.MCP.TimeoutMS, DefaultMCPTimeoutMS)
	}
	if cfg.MCP.MaxTools != DefaultMCPMaxTools {
		t.Errorf("mcp.max_tools = %d, want %d", cfg.MCP.MaxTools, DefaultMCPMaxTools)
	}
	if len(cfg.MCP.Servers) != 0 {
		t.Errorf("mcp.servers = %v, want 空", cfg.MCP.Servers)
	}
}

// TestMCPMergeDefaults はサーバごとの既定値の補完を固定する（§12.4）。
func TestMCPMergeDefaults(t *testing.T) {
	cfg, err := loadMCP(t, `{
	  "mcp": {
	    "servers": {
	      "github": {"transport": "stdio", "command": "npx", "args": ["-y", "server-github"]}
	    }
	  }
	}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.MCP.TimeoutMS != DefaultMCPTimeoutMS || cfg.MCP.MaxTools != DefaultMCPMaxTools {
		t.Errorf("mcp の既定値が補われていません: timeout=%d max_tools=%d", cfg.MCP.TimeoutMS, cfg.MCP.MaxTools)
	}
	server, ok := cfg.MCP.Servers["github"]
	if !ok {
		t.Fatal("mcp.servers.github がありません")
	}
	if server.ToolPrefix != "github" {
		t.Errorf("tool_prefix = %q, want github（サーバ名で補完）", server.ToolPrefix)
	}
	if !server.IsEnabled() {
		t.Error("enabled の既定が true ではありません")
	}
	if server.CallTimeoutMS != DefaultMCPCallTimeoutMS {
		t.Errorf("call_timeout_ms = %d, want %d", server.CallTimeoutMS, DefaultMCPCallTimeoutMS)
	}
	if server.DebugLog {
		t.Error("debug_log の既定が false ではありません")
	}
}

// TestMCPValidation は transport と必須キー・値の範囲の検証を固定する。
func TestMCPValidation(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "stdio の command が無い",
			body:    `{"mcp": {"servers": {"a": {"transport": "stdio"}}}}`,
			wantErr: "mcp.servers.a.command が空です",
		},
		{
			name:    "http の url が無い",
			body:    `{"mcp": {"servers": {"a": {"transport": "http"}}}}`,
			wantErr: "mcp.servers.a.url が空です",
		},
		{
			name:    "transport が空",
			body:    `{"mcp": {"servers": {"a": {"command": "x"}}}}`,
			wantErr: `mcp.servers.a.transport は "stdio" または "http" を指定してください`,
		},
		{
			name:    "transport が未対応",
			body:    `{"mcp": {"servers": {"a": {"transport": "sse", "url": "https://example.com"}}}}`,
			wantErr: `mcp.servers.a.transport は "stdio" または "http" を指定してください`,
		},
		{
			name:    "timeout_ms が負",
			body:    `{"mcp": {"timeout_ms": -1}}`,
			wantErr: "mcp.timeout_ms は 1 以上で指定してください",
		},
		{
			name:    "max_tools が負",
			body:    `{"mcp": {"max_tools": -5}}`,
			wantErr: "mcp.max_tools は 1 以上で指定してください",
		},
		{
			name:    "call_timeout_ms が負",
			body:    `{"mcp": {"servers": {"a": {"transport": "stdio", "command": "x", "call_timeout_ms": -1}}}}`,
			wantErr: "mcp.servers.a.call_timeout_ms は 1 以上で指定してください",
		},
		{
			name:    "サーバ名が空",
			body:    `{"mcp": {"servers": {"": {"transport": "stdio", "command": "x"}}}}`,
			wantErr: "mcp.servers のサーバ名が空です。サーバ名を指定してください",
		},
		{
			name:    "サーバ名が空白だけ",
			body:    `{"mcp": {"servers": {"  ": {"transport": "stdio", "command": "x"}}}}`,
			wantErr: "mcp.servers のサーバ名が空です。サーバ名を指定してください",
		},
		{
			name:    "サーバ名にスラッシュ",
			body:    `{"mcp": {"servers": {"a/b": {"transport": "stdio", "command": "x"}}}}`,
			wantErr: "mcp.servers のサーバ名に使用できない文字が含まれます（/ ? # %）: a/b",
		},
		{
			name:    "サーバ名にクエリ・フラグメント・パーセント",
			body:    `{"mcp": {"servers": {"a?b#c%d": {"transport": "stdio", "command": "x"}}}}`,
			wantErr: "mcp.servers のサーバ名に使用できない文字が含まれます（/ ? # %）: a?b#c%d",
		},
		{
			name: "tool_prefix が重複",
			body: `{"mcp": {"servers": {
			  "a": {"transport": "stdio", "command": "x", "tool_prefix": "same"},
			  "b": {"transport": "stdio", "command": "y", "tool_prefix": "same"}
			}}}`,
			wantErr: "mcp.servers.b.tool_prefix が mcp.servers.a と重複しています: same",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadMCP(t, test.body)
			if err == nil {
				t.Fatalf("Load が成功しました。エラー %q を期待", test.wantErr)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("エラー = %q, want %q を含む", err, test.wantErr)
			}
		})
	}
}

// TestMCPDisabledServerIsAccepted は enabled: false でも検証されることを固定する。
func TestMCPDisabledServerIsAccepted(t *testing.T) {
	cfg, err := loadMCP(t, `{"mcp": {"servers": {"a": {"transport": "http", "url": "https://example.com/mcp", "enabled": false}}}}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.MCP.Servers["a"].IsEnabled() {
		t.Error("enabled: false が保持されていません")
	}
}

// TestMCPSaveRoundTrip は Save が MCP 設定を JSON で往復できることを固定する。
func TestMCPSaveRoundTrip(t *testing.T) {
	cfg, err := loadMCP(t, `{"mcp": {"servers": {
	  "github": {"transport": "stdio", "command": "npx", "args": ["-y", "x"],
	             "env": {"TOKEN": "${TOKEN}"}, "cwd": "/tmp", "debug_log": true},
	  "docs": {"transport": "http", "url": "https://example.com/mcp", "headers": {"Authorization": "Bearer ${DOCS_TOKEN}"}}
	}}}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save が失敗しました: %v", err)
	}
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("保存した設定の読み込みに失敗しました: %v", err)
	}
	for _, want := range []string{`"transport": "stdio"`, `"env"`, `"headers"`, `"debug_log": true`, `"enabled": true`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("保存した config.json に %s がありません: %s", want, data)
		}
	}

	// 保存した内容を読み直しても同じ値になる。
	t.Setenv(EnvHome, cfg.Home)
	reloaded, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatalf("再読み込みが失敗しました: %v", err)
	}
	github := reloaded.MCP.Servers["github"]
	if github.Command != "npx" || !github.DebugLog || github.Cwd != "/tmp" {
		t.Errorf("github の設定が往復していません: %+v", github)
	}
	if got := github.Env["TOKEN"]; got != "${TOKEN}" {
		t.Errorf("env の値 = %q, want 生値 ${TOKEN}", got)
	}
	docs := reloaded.MCP.Servers["docs"]
	if docs.URL != "https://example.com/mcp" || docs.Headers["Authorization"] != "Bearer ${DOCS_TOKEN}" {
		t.Errorf("docs の設定が往復していません: %+v", docs)
	}
}

// TestMCPConfigSHA256 は指紋がキー名だけを見ることを固定する（§12.9）。
func TestMCPConfigSHA256(t *testing.T) {
	base := MCPServerConfig{
		Transport: "stdio",
		Command:   "npx",
		Args:      []string{"-y", "server"},
		Env:       map[string]string{"TOKEN": "plain", "OTHER": "1"},
	}
	same := base
	same.Env = map[string]string{"TOKEN": "encrypted-value", "OTHER": "2"}
	if base.ConfigSHA256() != same.ConfigSHA256() {
		t.Error("値だけが違う設定で指紋が変わりました（秘密情報を含めてはいけません）")
	}

	renamed := base
	renamed.Env = map[string]string{"TOKEN2": "plain", "OTHER": "1"}
	if base.ConfigSHA256() == renamed.ConfigSHA256() {
		t.Error("env のキー名が違う設定で指紋が同じです")
	}

	addedArgs := base
	addedArgs.Args = []string{"-y", "server", "--slim"}
	if base.ConfigSHA256() == addedArgs.ConfigSHA256() {
		t.Error("args が違う設定で指紋が同じです")
	}

	// tool_prefix と enabled は接続条件ではないため指紋に含めない。
	otherPrefix := base
	otherPrefix.ToolPrefix = "different"
	otherPrefix.Enabled = new(bool)
	if base.ConfigSHA256() != otherPrefix.ConfigSHA256() {
		t.Error("tool_prefix / enabled で指紋が変わりました")
	}
}

// TestMCPCacheFile は mcp.cache_file の既定値と相対パスの解決を固定する（§12.4）。
func TestMCPCacheFile(t *testing.T) {
	t.Run("未指定は既定パス", func(t *testing.T) {
		cfg, err := loadMCP(t, `{}`)
		if err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		want := filepath.Join(cfg.Home, "mcp", "tools.json")
		if cfg.MCP.CacheFile != want {
			t.Errorf("mcp.cache_file = %q, want %q", cfg.MCP.CacheFile, want)
		}
	})

	t.Run("相対パスは Home 基準", func(t *testing.T) {
		cfg, err := loadMCP(t, `{"mcp": {"cache_file": "custom/tools.json"}}`)
		if err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		want := filepath.Join(cfg.Home, "custom/tools.json")
		if cfg.MCP.CacheFile != want {
			t.Errorf("mcp.cache_file = %q, want %q", cfg.MCP.CacheFile, want)
		}
	})

	t.Run("絶対パスはそのまま", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "cache.json")
		encoded, err := json.Marshal(path)
		if err != nil {
			t.Fatalf("パスの JSON 化に失敗しました: %v", err)
		}
		cfg, err := loadMCP(t, `{"mcp": {"cache_file": `+string(encoded)+`}}`)
		if err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		if cfg.MCP.CacheFile != path {
			t.Errorf("mcp.cache_file = %q, want %q", cfg.MCP.CacheFile, path)
		}
	})
}

// TestMCPConfigPathDefault は既定の config.json に mcp の既定値が入ることを固定する。
func TestMCPConfigPathDefault(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv(EnvHome, home)
	cfg, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("生成した config.json の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"mcp"`) {
		t.Errorf("既定の config.json に mcp がありません: %s", data)
	}
}
