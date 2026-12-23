package chat_test

import (
	"os"
	"testing"

	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/web/chat"
)

// TestReloadConfigAppliesToNewSessions は再読み込み後の設定が新しいセッションへ伝わり、
// 既存セッションはスナップショット優先（R-CFG-2）のままであることを固定する。
func TestReloadConfigAppliesToNewSessions(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	// Save 後の再読み込みでも検証が通るよう、保存前にタイムアウトを入れる。
	f.cfg.Providers["fake"] = func(p config.ProviderConfig) config.ProviderConfig {
		p.TimeoutSeconds = 10
		return p
	}(f.cfg.Providers["fake"])
	oldSession := f.createSession("fake-model")

	// config.json を書き換える（progress_updates を変えて保存する）。
	f.cfg.Agent.ProgressUpdates = false
	if err := f.cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	// メモリ側だけ戻しておき、ディスクと食い違う状態を作る。
	f.cfg.Agent.ProgressUpdates = true

	if err := f.service.ReloadConfig(t.Context()); err != nil {
		t.Fatalf("ReloadConfig に失敗しました: %v", err)
	}
	if got := f.service.Config().Agent.ProgressUpdates; got {
		t.Errorf("再読み込み後の progress_updates = %v, want false", got)
	}
	if got := f.cfg.Agent.ProgressUpdates; got {
		t.Errorf("共有設定の progress_updates = %v, want false", got)
	}

	newSession := f.createSession("fake-model")
	if got := newSession.Snapshot().Agent.ProgressUpdates; got {
		t.Errorf("新しいセッションのスナップショット progress_updates = %v, want false", got)
	}
	if got := oldSession.Snapshot().Agent.ProgressUpdates; !got {
		t.Errorf("既存セッションのスナップショット progress_updates = %v, want true", got)
	}
	if f.service.ConfigChanged() {
		t.Error("再読み込み後に変更ありと判定されています")
	}
}

// TestMCPRefreshCompletedUpdatesOnlyMCPChangeBaseline は MCP 更新完了後に MCP 画面の警告が消え、
// 設定再読み込み画面の変更検知は維持されることを固定する。
func TestMCPRefreshCompletedUpdatesOnlyMCPChangeBaseline(t *testing.T) {
	f := newFixture(t, 0)
	f.cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "https://example.com/mcp"},
	}
	if err := f.cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	if !f.service.MCPSettings(t.Context()).ConfigChanged {
		t.Fatal("変更後の MCP 設定に変更ありと判定されていません")
	}
	if !f.service.ConfigChanged() {
		t.Fatal("変更後の config.json に変更ありと判定されていません")
	}

	f.service.MCPRefreshCompleted()

	if f.service.MCPSettings(t.Context()).ConfigChanged {
		t.Error("MCP 更新完了後も MCP 設定に変更ありと判定されています")
	}
	if !f.service.ConfigChanged() {
		t.Error("MCP 更新完了で設定再読み込み画面の変更検知まで消えています")
	}
}

// TestReloadConfigKeepsStartupFixedItems は起動時に固定される項目が
// 再読み込みでも変わらないことを固定する。
func TestReloadConfigKeepsStartupFixedItems(t *testing.T) {
	f := newFixture(t, 0)
	f.cfg.Server.Addr = "127.0.0.1:9999"
	f.cfg.Subagent.MaxConcurrent = 9
	if err := f.cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	f.cfg.Server.Addr = "127.0.0.1:8787"
	f.cfg.Subagent.MaxConcurrent = 2

	if err := f.service.ReloadConfig(t.Context()); err != nil {
		t.Fatalf("ReloadConfig に失敗しました: %v", err)
	}
	if got := f.service.Config().Server.Addr; got != "127.0.0.1:8787" {
		t.Errorf("addr = %q, want 起動時の 127.0.0.1:8787", got)
	}
	if got := f.service.Config().Subagent.MaxConcurrent; got != 2 {
		t.Errorf("subagent.max_concurrent = %d, want 起動時の 2", got)
	}
}

// TestReloadConfigReadsStartupHomeNotEnv は --home 起動時に FREEMAN_HOME と保存先が
// 食い違っても起動時の保存先を読むことを固定する。
func TestReloadConfigReadsStartupHomeNotEnv(t *testing.T) {
	f := newFixture(t, 0)
	// 起動時に --home で保存先を指定した状態を再現する（環境変数は別ディレクトリを向く）。
	t.Setenv(config.EnvHome, t.TempDir())
	// マーカーはファイル設定の progress_updates を使う（max_duration_m は DB の
	// appconfig が正のため、ファイル再読み込みの確認には向かない）。
	f.cfg.Agent.ProgressUpdates = false
	if err := f.cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	f.cfg.Agent.ProgressUpdates = true
	if err := f.service.ReloadConfig(t.Context()); err != nil {
		t.Fatalf("ReloadConfig に失敗しました: %v", err)
	}
	if got := f.service.Config().Agent.ProgressUpdates; got {
		t.Errorf("再読み込み後の progress_updates = %v, want false（起動時保存先の値）", got)
	}
}

// TestReloadConfigInvalidJSONKeepsCurrent は不正な JSON で再読み込みが失敗し、
// 現在の設定が変わらないことを固定する。
func TestReloadConfigInvalidJSONKeepsCurrent(t *testing.T) {
	f := newFixture(t, 0)
	if err := os.WriteFile(f.cfg.ConfigPath, []byte("{壊れた_json"), 0o600); err != nil {
		t.Fatalf("壊れた config.json の書き込みに失敗しました: %v", err)
	}
	before := f.service.Config().Agent.ProgressUpdates
	if err := f.service.ReloadConfig(t.Context()); err == nil {
		t.Fatal("壊れた config.json なのに ReloadConfig が成功しました")
	}
	if got := f.service.Config().Agent.ProgressUpdates; got != before {
		t.Errorf("失敗後の progress_updates = %v, want %v", got, before)
	}
	if !f.service.ConfigChanged() {
		t.Error("壊れた config.json が変更ありと判定されていません")
	}
}

// TestSetMCPServerEnabledReadsStartupHomeNotEnv は Repos 無し（ファイル）経路でも
// --home 起動時に FREEMAN_HOME ではなく起動時の保存先を読むことを固定する。
func TestSetMCPServerEnabledReadsStartupHomeNotEnv(t *testing.T) {
	f := newFixture(t, 0)
	enabled := true
	f.cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: "https://example.com/mcp", Enabled: &enabled, CallTimeoutMS: 1000},
	}
	if err := f.cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	// Repos.Config が nil のファイル経路で、環境変数が別ディレクトリを向いた状態を作る。
	service, err := chat.New(chat.Options{
		Config: f.cfg, Sessions: f.sessions, Models: f.models, Runs: f.runs,
		Repos: &repository.Repos{Sessions: f.repos.Sessions},
	})
	if err != nil {
		t.Fatalf("Service の生成に失敗しました: %v", err)
	}
	t.Setenv(config.EnvHome, t.TempDir())
	if err := service.SetMCPServerEnabled(t.Context(), "docs", false); err != nil {
		t.Fatalf("SetMCPServerEnabled に失敗しました: %v", err)
	}
	got := f.service.MCPSettings(t.Context()).Servers
	if len(got) != 1 || got[0].Enabled {
		t.Errorf("MCPSettings().Servers = %+v, want docs が無効", got)
	}
}
