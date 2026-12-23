package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"freeman/internal/apperr"
	"freeman/internal/config"
)

// msgMCPServerNotFound は MCP サーバが見つからないときの文言。
const msgMCPServerNotFound = "MCP サーバが見つかりません"

// MCPSettings は /options に出す config.json の MCP 設定（§12.14）。
//
// env と headers はキーも値も含めない（R-MCP-8 / A45）。
type MCPSettings struct {
	// MaxTools は全サーバ合計の公開上限。
	MaxTools int
	// TimeoutMS は initialize と tools/list のタイムアウト。
	TimeoutMS int
	// Servers はサーバ設定（名前昇順）。
	Servers []MCPServerSettings
	// ConfigChanged は起動後に config.json が変わったことを表す（§12.14）。
	ConfigChanged bool
	// AlwaysPublic は現在の config.json の tools.search.always_public。
	AlwaysPublic []string
}

// MCPServerSettings は MCP サーバ 1 台の表示用の設定。
type MCPServerSettings struct {
	// Name はサーバ名。
	Name string
	// Transport は "stdio" または "http"。
	Transport string
	// Target は command（stdio）または url（http）。
	// args / env / headers は秘密情報を含みうるため返さない（R-MCP-8）。
	Target string
	// Enabled は config.json の現在値。
	Enabled bool
}

// MCPRefreshCompleted は MCP の更新が完了した時点の config.json を、MCP 画面の変更検知基準にする。
// 全体設定の再読み込み用ハッシュは更新せず、MCP 以外の未反映設定を別画面で検知できるようにする。
func (s *Service) MCPRefreshCompleted() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hash := configFileSHA256(configPath(s.cfg)); hash != "" {
		s.mcpConfigSHA256 = hash
	}
}

// MCPSettings は config.json の MCP 設定を表示用に返す。
//
// 画面は常に config.json の現在値を見せる（「最新の状態に更新」で読み直す前提）。
// GET で呼ばれるため、ディレクトリやファイルを作らない config.ReadMCP を使う
// （config.Load は未存在時に既定設定を生成する副作用を持つ）。
// 読み直せないときは起動時のスナップショットを使う。
func (s *Service) MCPSettings(ctx context.Context) MCPSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	mcpCfg := s.cfg.MCP
	if fresh, err := config.ReadMCP(configPath(s.cfg)); err != nil {
		s.logger.Warn("config.json を読み直せないため起動時の MCP 設定を表示します", "error", err)
	} else {
		mcpCfg = fresh
	}
	// 有効／無効は config テーブルが正なので、ファイル表示の上に DB の値を重ねる。
	if s.repos != nil && s.repos.Config != nil && len(mcpCfg.Servers) > 0 {
		servers := make(map[string]config.MCPServerConfig, len(mcpCfg.Servers))
		maps.Copy(servers, mcpCfg.Servers)
		mcpCfg.Servers = servers
		for name, server := range mcpCfg.Servers {
			value, ok, err := s.repos.Config.Get(ctx, config.KeyMCPServerEnabledPrefix+name)
			if err != nil {
				s.logger.Warn("MCP サーバの有効設定(DB)を読めませんでした", "server", name, "error", err)
				continue
			}
			if !ok {
				continue
			}
			enabled := value == "1"
			server.Enabled = &enabled
			mcpCfg.Servers[name] = server
		}
	}
	settings := MCPSettings{MaxTools: mcpCfg.MaxTools, TimeoutMS: mcpCfg.TimeoutMS}
	// tools 節も現在の config.json を基準にする（R-TS-16）。読めないときは起動時の値へ落とす。
	if tools, err := config.ReadTools(configPath(s.cfg)); err != nil {
		s.logger.Warn("config.json を読み直せないため起動時の tools 設定を表示します", "error", err)
		settings.AlwaysPublic = s.cfg.Tools.Search.AlwaysPublic
	} else {
		settings.AlwaysPublic = tools.Search.AlwaysPublic
	}
	// MCP 画面の基準から config.json が変わっていれば「変更されています」を出す（§12.14）。
	if s.mcpConfigSHA256 != "" {
		settings.ConfigChanged = configFileSHA256(configPath(s.cfg)) != s.mcpConfigSHA256
	}
	for _, name := range slices.Sorted(maps.Keys(mcpCfg.Servers)) {
		server := mcpCfg.Servers[name]
		target := server.Command
		if server.Transport == "http" {
			target = server.URL
		}
		settings.Servers = append(settings.Servers, MCPServerSettings{
			Name:      name,
			Transport: server.Transport,
			Target:    target,
			Enabled:   server.IsEnabled(),
		})
	}
	return settings
}

// SetMCPServerEnabled は MCP サーバの enabled を保存する（§12.14）。
//
// 反映は「最新の状態に更新」（D-MCP-1 / D-MCP-3）。起動時のスナップショットで書き戻すと、
// 起動中に config.json を手編集した内容（サーバ追加など）を失うため、ディスクから
// 読み直した新鮮な設定の enabled だけを変えて保存する。API キーは復号済みの状態で
// 読み込まれるので、Save が 1 層だけ暗号化し直す。
func (s *Service) SetMCPServerEnabled(ctx context.Context, name string, enabled bool) error {
	name = strings.TrimSpace(name)

	s.mu.Lock()
	defer s.mu.Unlock()
	// DB 経路（config テーブル）を正とする。Repos が無いテストでは従来どおりファイルへ書く。
	if s.repos != nil && s.repos.Config != nil {
		if _, ok := s.cfg.MCP.Servers[name]; !ok {
			return apperr.New(apperr.KindNotFound, msgMCPServerNotFound+": "+name, nil)
		}
		previous := s.cfg.MCP.Servers[name]
		if err := s.cfg.SetMCPServerEnabled(ctx, s.repos.Config, name, enabled); err != nil {
			s.cfg.MCP.Servers[name] = previous
			return fmt.Errorf("MCP サーバの設定を保存できませんでした: %w", err)
		}
		s.logger.Info("MCP サーバの有効・無効を保存しました", "server", name, "enabled", enabled)
		return nil
	}
	fresh, err := config.LoadWithOptions(s.logger, config.LoadOptions{Home: s.cfg.Home})
	if err != nil {
		return fmt.Errorf("config.json を読み直せませんでした: %w", err)
	}
	server, ok := fresh.MCP.Servers[name]
	if !ok {
		return apperr.New(apperr.KindNotFound, msgMCPServerNotFound+": "+name, nil)
	}
	value := enabled
	server.Enabled = &value
	fresh.MCP.Servers[name] = server
	if err := fresh.Save(); err != nil {
		return fmt.Errorf("MCP サーバの設定を保存できませんでした: %w", err)
	}

	// メモリ上の設定は enabled だけを合わせる（他の値は起動時のスナップショットのまま）。
	if current, ok := s.cfg.MCP.Servers[name]; ok {
		current.Enabled = &value
		s.cfg.MCP.Servers[name] = current
	}
	s.logger.Info("MCP サーバの有効・無効を保存しました", "server", name, "enabled", enabled)
	return nil
}

// configPath は config.json の絶対パスを返す。
func configPath(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if cfg.ConfigPath != "" {
		return cfg.ConfigPath
	}
	return filepath.Join(cfg.Home, config.ConfigFileName)
}

// configFileSHA256 は config.json の内容の SHA-256 を返す。読めなければ空。
func configFileSHA256(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
