package config_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"freeman/internal/config"
)

// loadTestConfig は一時 FREEMAN_HOME の既定設定を返す。
func loadTestConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv(config.EnvHome, t.TempDir())
	cfg, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	return cfg
}

func TestSnapshotOmitsAPIKeys(t *testing.T) {
	cfg := loadTestConfig(t)
	profile := cfg.Providers["opencode-go"]
	profile.APIKey = "oc_sk_secret"
	profile.Headers = map[string]string{"X-Client": "freeman"}
	profile.RequestExtra = map[string]any{"stream_options": map[string]any{"include_usage": true}}
	cfg.Providers["opencode-go"] = profile

	snapshot := cfg.Snapshot()
	if got := snapshot.Providers["opencode-go"].APIKey; got != "" {
		t.Errorf("スナップショットの api_key = %q, want 空", got)
	}
	if cfg.Providers["opencode-go"].APIKey != "oc_sk_secret" {
		t.Error("Snapshot が元の設定を書き換えています")
	}
	if got := snapshot.Providers["opencode-go"].Headers["X-Client"]; got != "freeman" {
		t.Errorf("headers が複製されていません: %q", got)
	}

	// debug_log もスナップショットに保存される（実行時は現在の設定を優先して上書きする）。
	profileWithDebug := cfg.Providers["opencode-go"]
	profileWithDebug.DebugLog = true
	cfg.Providers["opencode-go"] = profileWithDebug
	snapshotDebug := cfg.Snapshot()
	if !snapshotDebug.Providers["opencode-go"].DebugLog {
		t.Error("スナップショットに debug_log が保存されていません")
	}

	// 複製した headers を書き換えても元の設定に影響しない。
	snapshot.Providers["opencode-go"].Headers["X-Client"] = "changed"
	if cfg.Providers["opencode-go"].Headers["X-Client"] != "freeman" {
		t.Error("headers が共有されています")
	}
}

func TestMarshalParseSnapshotRoundTrip(t *testing.T) {
	cfg := loadTestConfig(t)
	snapshot := cfg.Snapshot()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}

	loaded, err := config.ParseSnapshot(string(data))
	if err != nil {
		t.Fatalf("ParseSnapshot が失敗しました: %v", err)
	}
	if loaded.DefaultProvider != snapshot.DefaultProvider {
		t.Errorf("default_provider = %q, want %q", loaded.DefaultProvider, snapshot.DefaultProvider)
	}
	if loaded.Agent.BashTimeoutSec != snapshot.Agent.BashTimeoutSec {
		t.Errorf("agent 設定が一致しません: %+v", loaded.Agent)
	}
	if loaded.Providers["openrouter"].BaseURL != snapshot.Providers["openrouter"].BaseURL {
		t.Errorf("providers が一致しません: %+v", loaded.Providers["openrouter"])
	}
}

func TestParseSnapshotRejectsBrokenJSON(t *testing.T) {
	if _, err := config.ParseSnapshot("{broken"); err == nil {
		t.Fatal("不正な JSON でエラーになりませんでした")
	}
}

// TestForSessionFixesCacheConfigAtStart は R-CFG-2 / R-CCH-4 を確認する。
//
// キャッシュに関わる設定はセッション開始時のスナップショットから固定され、途中の
// ユーザー設定変更では変わらない。API キーだけは現在の設定から補う（R-CFG-3）。
func TestForSessionFixesCacheConfigAtStart(t *testing.T) {
	cfg := loadTestConfig(t)
	profile := cfg.Providers["opencode-go"]
	profile.BaseURL = "https://start.example/v1"
	profile.SessionHeader = "x-opencode-session"
	profile.UserAgent = "freeman/start"
	profile.APIKey = "oc_sk_old"
	cfg.Providers["opencode-go"] = profile
	cfg.Agent.BashTimeoutSec = 60
	cfg.ModelOverrides = map[string]config.ModelOverride{
		"kimi-k3": {Pricing: config.Pricing{Input: 1}},
	}
	snapshot := cfg.Snapshot()

	// セッション開始後にユーザー設定を変える。
	changed := cfg.Providers["opencode-go"]
	changed.BaseURL = "https://changed.example/v1"
	changed.SessionHeader = "x-changed-session"
	changed.UserAgent = "freeman/changed"
	changed.APIKey = "oc_sk_new"
	cfg.Providers["opencode-go"] = changed
	cfg.Agent.BashTimeoutSec = 999
	cfg.ModelOverrides = map[string]config.ModelOverride{
		"kimi-k3": {Pricing: config.Pricing{Input: 9}},
	}

	effective := cfg.ForSession(&snapshot)
	got := effective.Providers["opencode-go"]
	if got.BaseURL != "https://start.example/v1" {
		t.Errorf("base_url = %q, want スナップショットの値", got.BaseURL)
	}
	if got.SessionHeader != "x-opencode-session" {
		t.Errorf("session_header = %q, want スナップショットの値", got.SessionHeader)
	}
	if got.UserAgent != "freeman/start" {
		t.Errorf("user_agent = %q, want スナップショットの値", got.UserAgent)
	}
	if got.APIKey != "oc_sk_new" {
		t.Errorf("api_key = %q, want 現在の設定の値", got.APIKey)
	}
	if got.DebugLog {
		t.Errorf("debug_log = true, want false（スナップショットの値）")
	}

	// debug_log は診断用でキャッシュに関わらないため、現在の設定を優先する。
	// セッション開始後に debug_log を有効にした場合、ForSession は true を返す。
	startSnapshot := cfg.Snapshot()
	enabled := cfg.Providers["opencode-go"]
	enabled.DebugLog = true
	cfg.Providers["opencode-go"] = enabled
	if got := cfg.ForSession(&startSnapshot).Providers["opencode-go"].DebugLog; !got {
		t.Error("debug_log = false, want true（現在の設定の値）")
	}
	if effective.Agent.BashTimeoutSec != 60 {
		t.Errorf("agent.bash_timeout_s = %d, want スナップショットの値", effective.Agent.BashTimeoutSec)
	}
	if pricing := effective.ModelOverrides["kimi-k3"].Pricing.Input; pricing != 1 {
		t.Errorf("model_overrides の単価 = %v, want スナップショットの値", pricing)
	}
	// 元の設定は書き換えない。
	if cfg.Providers["opencode-go"].BaseURL != "https://changed.example/v1" {
		t.Error("ForSession が元の設定を書き換えています")
	}
}

// TestSnapshotCloneKeepsOriginal は Clone が深い複製であることを確認する。
func TestSnapshotCloneKeepsOriginal(t *testing.T) {
	cfg := loadTestConfig(t)
	profile := cfg.Providers["opencode-go"]
	profile.Headers = map[string]string{"X-Client": "freeman"}
	cfg.Providers["opencode-go"] = profile
	cfg.Tools.Search.Pinned = []config.PinnedTool{{Name: "tool-a", Parameters: []byte(`{"type":"object"}`)}}
	original := cfg.Snapshot()

	cloned := original.Clone()
	cloned.Providers["opencode-go"].Headers["X-Client"] = "changed"
	entry := cloned.Providers["opencode-go"]
	entry.APIKey = "leaked"
	cloned.Providers["opencode-go"] = entry
	cloned.Tools.Search.Pinned[0].Parameters = []byte(`{"changed":true}`)
	cloned.Agent.BashTimeoutSec = 9999
	if original.Providers["opencode-go"].Headers["X-Client"] != "freeman" {
		t.Error("Clone の Headers 変更が元のスナップショットへ漏れています")
	}
	if original.Providers["opencode-go"].APIKey != "" {
		t.Error("Clone の API キー変更が元のスナップショットへ漏れています")
	}
	if string(original.Tools.Search.Pinned[0].Parameters) != `{"type":"object"}` {
		t.Error("Clone の Parameters 変更が元のスナップショットへ漏れています")
	}
	if original.Agent.BashTimeoutSec == 9999 {
		t.Error("Clone の Agent 変更が元のスナップショットへ漏れています")
	}
	// MarshalSnapshot は API キーを含まない（保存層で保証する）。
	cloned.Providers["openrouter"] = config.ProviderConfig{APIKey: "secret"}
	data, err := config.MarshalSnapshot(cloned)
	if err != nil {
		t.Fatalf("MarshalSnapshot が失敗しました: %v", err)
	}
	if strings.Contains(data, "secret") || strings.Contains(data, "leaked") {
		t.Errorf("MarshalSnapshot の出力に API キーが含まれています: %s", data)
	}
}

// TestSnapshotExcludesMaxDurationMin は max_duration_m がスナップショット型・JSON から
// 除外され、ForSession がライブ設定の値を保持することを確認する。
func TestSnapshotExcludesMaxDurationMin(t *testing.T) {
	cfg := loadTestConfig(t)
	cfg.Agent.MaxDurationMin = 15
	cfg.Subagent.MaxDurationMin = 45

	snapshot := cfg.Snapshot()
	data, err := config.MarshalSnapshot(&snapshot)
	if err != nil {
		t.Fatalf("MarshalSnapshot が失敗しました: %v", err)
	}
	if strings.Contains(data, "max_duration_m") {
		t.Errorf("スナップショット JSON に max_duration_m が含まれています: %s", data)
	}

	// スナップショット作成後にライブ値を変更する。
	cfg.Agent.MaxDurationMin = 90
	cfg.Subagent.MaxDurationMin = 0
	effective := cfg.ForSession(&snapshot)
	if effective.Agent.MaxDurationMin != 90 {
		t.Errorf("effective.Agent.MaxDurationMin = %d, want 90（ライブ値）", effective.Agent.MaxDurationMin)
	}
	if effective.Subagent.MaxDurationMin != 0 {
		t.Errorf("effective.Subagent.MaxDurationMin = %d, want 0（ライブ値）", effective.Subagent.MaxDurationMin)
	}
}
