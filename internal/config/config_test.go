package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"freeman/internal/secret"
	"freeman/internal/testutil"
)

// writeConfig は home に config.json を指定モードで作成する。
func writeConfig(t *testing.T, home, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(home, ConfigFileName)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("設定ファイルの作成に失敗しました: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("権限の設定に失敗しました: %v", err)
	}
	fillTestConfig(t, home)
	return path
}

// loadIn は FREEMAN_HOME を home にして設定を読み込む。
// 既存ファイルには既定プロファイルなどを補わないため、テスト用の基本設定を先に埋める。
func loadIn(t *testing.T, home string) (*Config, string) {
	t.Helper()
	t.Setenv(EnvHome, home)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	cfg, err := Load(logger)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v\nlog: %s", err, buf.String())
	}
	return cfg, buf.String()
}

// fillTestConfig は home の config.json に、無い節だけテスト用の基本設定を足す。
func fillTestConfig(t *testing.T, home string) {
	t.Helper()
	path := filepath.Join(home, ConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return
	}
	var filled bool
	if _, ok := doc["providers"]; !ok {
		doc["providers"] = map[string]any{
			"opencode-go": map[string]any{
				"protocol":        "openai-chat",
				"base_url":        "https://example.test/v1",
				"user_agent":      DefaultUserAgent,
				"timeout_seconds": 300,
			},
		}
		doc["default_provider"] = "opencode-go"
		filled = true
	}
	if !filled {
		return
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("テスト設定の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("テスト設定の書き込みに失敗しました: %v", err)
	}
}

// TestProviderProtocolValidation は openai-responses を読み込め、未知の値を設定エラーにすることを確認する（A77）。
func TestProviderProtocolValidation(t *testing.T) {
	t.Run("openai-responses を読み込む", func(t *testing.T) {
		home := t.TempDir()
		writeConfig(t, home, `{"default_provider": "opencode-go-responses", "providers": {"opencode-go-responses": {"protocol": "openai-responses", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 300}}}`, 0o600)
		t.Setenv(EnvHome, home)
		cfg, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
		if err != nil {
			t.Fatalf("openai-responses の読み込みに失敗しました: %v", err)
		}
		if _, ok := cfg.Providers["opencode-go-responses"]; !ok {
			t.Fatalf("opencode-go-responses が読み込まれていません: %+v", cfg.Providers)
		}
	})
	t.Run("未知の値は設定エラー", func(t *testing.T) {
		home := t.TempDir()
		writeConfig(t, home, `{"providers": {"opencode-go": {"protocol": "anthropic-messages"}}}`, 0o600)
		t.Setenv(EnvHome, home)
		_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
		if err == nil {
			t.Fatal("未知プロトコルが受理されています")
		}
		if !strings.Contains(err.Error(), "protocol") {
			t.Errorf("エラーに protocol が含まれていません: %s", err)
		}
	})
}

func TestLoadCreatesDefaultConfig(t *testing.T) {
	home := filepath.Join(t.TempDir(), "freeman-home")
	t.Setenv(EnvHome, home)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	cfg, err := Load(logger)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}

	path := filepath.Join(home, ConfigFileName)
	if cfg.Home != home {
		t.Errorf("Home = %q, want %q", cfg.Home, home)
	}
	if cfg.ConfigPath != path {
		t.Errorf("ConfigPath = %q, want %q", cfg.ConfigPath, path)
	}

	testutil.AssertFileMode(t, cfg.ConfigPath, 0o600)
	testutil.AssertFileMode(t, home, 0o700)
	if !strings.Contains(buf.String(), "設定ファイルを生成しました") {
		t.Errorf("生成ログがありません: %s", buf.String())
	}

	if cfg.Server.Addr != "127.0.0.1:8108" {
		t.Errorf("server.addr = %q, want 127.0.0.1:8108", cfg.Server.Addr)
	}
	if cfg.Server.BasePath != "" {
		t.Errorf("server.base_path = %q, want 空", cfg.Server.BasePath)
	}
	if cfg.Server.OpenBrowser {
		t.Error("server.open_browser = true, want false")
	}
	if cfg.Server.ShutdownTimeoutSec != 10 {
		t.Errorf("server.shutdown_timeout_sec = %d, want 10", cfg.Server.ShutdownTimeoutSec)
	}
	if cfg.Server.MaxConcurrentRuns != 4 {
		t.Errorf("server.max_concurrent_runs = %d, want 4", cfg.Server.MaxConcurrentRuns)
	}
	if want := []string{"localhost", "127.0.0.1"}; !reflect.DeepEqual(cfg.Server.AllowedHosts, want) {
		t.Errorf("server.allowed_hosts = %v, want %v", cfg.Server.AllowedHosts, want)
	}
	if cfg.DefaultProvider != DefaultProviderName {
		t.Errorf("default_provider = %q, want %q", cfg.DefaultProvider, DefaultProviderName)
	}
	if len(cfg.Providers) != 4 {
		t.Fatalf("providers 数 = %d, want 4", len(cfg.Providers))
	}
	openCode := cfg.Providers["opencode-go"]
	if openCode.BaseURL != "https://opencode.ai/inference/go/openai/v1" {
		t.Errorf("opencode-go.base_url = %q", openCode.BaseURL)
	}
	if openCode.ModelsURL != "https://opencode.ai/inference/go/v1/models" {
		t.Errorf("opencode-go.models_url = %q", openCode.ModelsURL)
	}
	if openCode.SessionHeader != "x-opencode-session" {
		t.Errorf("opencode-go.session_header = %q", openCode.SessionHeader)
	}
	openRouter := cfg.Providers["openrouter"]
	if openRouter.SessionHeader != "x-session-id" {
		t.Errorf("openrouter.session_header = %q", openRouter.SessionHeader)
	}
	if openRouter.Headers["X-Title"] != "Freeman" {
		t.Errorf("openrouter.headers = %v", openRouter.Headers)
	}
	commandCode := cfg.Providers["commandcode-goat"]
	if commandCode.BaseURL != "https://api.commandcode.ai/provider/v1" {
		t.Errorf("commandcode-goat.base_url = %q", commandCode.BaseURL)
	}
	if commandCode.APIKeyEnv != "CMD_API_KEY" {
		t.Errorf("commandcode-goat.api_key_env = %q", commandCode.APIKeyEnv)
	}
	if commandCode.Headers["x-cmd-zdr"] != "1" {
		t.Errorf("commandcode-goat.headers[x-cmd-zdr] = %q, want 1（ZDR 強制）", commandCode.Headers["x-cmd-zdr"])
	}
	if commandCode.SessionHeader != "CommandCode-Session-Id" {
		t.Errorf("commandcode-goat.session_header = %q, want CommandCode-Session-Id（2026-12-23 から必須）", commandCode.SessionHeader)
	}
	gemini := cfg.Providers["gemini"]
	if gemini.Protocol != "gemini" {
		t.Errorf("gemini.protocol = %q, want gemini", gemini.Protocol)
	}
	if gemini.BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Errorf("gemini.base_url = %q", gemini.BaseURL)
	}
	if gemini.APIKeyEnv != "GEMINI_API_KEY" {
		t.Errorf("gemini.api_key_env = %q, want GEMINI_API_KEY", gemini.APIKeyEnv)
	}
	if gemini.DefaultModel != "gemini-4-helium" {
		t.Errorf("gemini.default_model = %q, want gemini-4-helium", gemini.DefaultModel)
	}
	if cfg.Providers["opencode-go"].UserAgent != DefaultUserAgent {
		t.Errorf("user_agent = %q, want %q", cfg.Providers["opencode-go"].UserAgent, DefaultUserAgent)
	}
	if want := filepath.Join(home, "freeman.sqlite"); cfg.DB.Path != want {
		t.Errorf("db.path = %q, want %q", cfg.DB.Path, want)
	}
	if cfg.Agent.ReasoningEffort != "high" || cfg.Agent.BashTimeoutSec != 120 ||
		cfg.Agent.ToolOutputMaxChars != 4000 || cfg.Agent.MaxDurationMin != 0 ||
		cfg.Agent.MaxCostUSD != 0 || !cfg.Agent.ProgressUpdates {
		t.Errorf("agent の既定値が不正です: %+v", cfg.Agent)
	}
	if !cfg.Agent.Compaction.Enabled || cfg.Agent.Compaction.KeepRecentTokens != 20000 {
		t.Errorf("agent.compaction の既定値が不正です: %+v", cfg.Agent.Compaction)
	}
	if cfg.Agent.RequestMaxRetries != 4 || cfg.Agent.StreamMaxRetries != 5 ||
		cfg.Agent.StreamIdleTimeoutMS != 300000 {
		t.Errorf("agent の再試行既定値が不正です: %+v", cfg.Agent)
	}
	if cfg.Log.Dir != "" {
		t.Errorf("log.dir = %q, want 空", cfg.Log.Dir)
	}
	if cfg.Limits.AttachmentMaxBytes != 2<<20 ||
		cfg.Limits.AttachmentRequestBytes != 4<<20 ||
		cfg.Limits.MessageMaxRunes != 20000 {
		t.Errorf("limits の既定値が不正です: %+v", cfg.Limits)
	}

	// 生成したファイルはそのまま再読み込みできる。
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("設定ファイルの読み込みに失敗しました: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(written, &raw); err != nil {
		t.Fatalf("生成した設定ファイルが不正な JSON です: %v", err)
	}
	if strings.Contains(string(written), "secret") {
		t.Error("生成した設定ファイルに秘密情報が含まれています")
	}
}

// TestLoadReadsExistingConfigDoesNotMergeProviderDefaults は、既存の config.json に
// 既定のプロファイルを補わないこと（既定は生成時だけ書き込む）を確認する。
func TestLoadReadsExistingConfigDoesNotMergeProviderDefaults(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{
  "server": {
    "addr": "127.0.0.1:9999",
    "open_browser": false,
    "allowed_hosts": ["example.test"]
  },
  "default_provider": "openrouter",
  "providers": {
    "openrouter": {
      "protocol": "openai-chat",
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "test-key",
      "default_model": "test-model",
      "user_agent": "test-agent/1.0",
      "timeout_seconds": 60
    }
  },
  "db": {"path": "data/freeman.sqlite"},
  "log": {"dir": "log"},
  "agent": {"max_duration_m": 15, "progress_updates": false},
  "limits": {"message_max_runes": 100}
}`, 0o600)

	cfg, logged := loadIn(t, home)

	if cfg.Server.Addr != "127.0.0.1:9999" {
		t.Errorf("server.addr = %q, want 127.0.0.1:9999", cfg.Server.Addr)
	}
	if cfg.Server.OpenBrowser {
		t.Error("server.open_browser = true, want false")
	}
	if want := []string{"example.test"}; !reflect.DeepEqual(cfg.Server.AllowedHosts, want) {
		t.Errorf("server.allowed_hosts = %v, want %v", cfg.Server.AllowedHosts, want)
	}
	if cfg.DefaultProvider != "openrouter" {
		t.Errorf("default_provider = %q, want openrouter", cfg.DefaultProvider)
	}
	openRouter := cfg.Providers["openrouter"]
	if openRouter.APIKey != "test-key" {
		t.Errorf("openrouter.api_key が読めていません")
	}
	if openRouter.DefaultModel != "test-model" {
		t.Errorf("openrouter.default_model = %q, want test-model", openRouter.DefaultModel)
	}
	if openRouter.TimeoutSeconds != 60 {
		t.Errorf("openrouter.timeout_seconds = %d, want 60", openRouter.TimeoutSeconds)
	}
	if openRouter.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("openrouter.base_url = %q", openRouter.BaseURL)
	}
	if openRouter.UserAgent != "test-agent/1.0" {
		t.Errorf("openrouter.user_agent = %q, want test-agent/1.0（書いた値のまま）", openRouter.UserAgent)
	}
	if _, ok := cfg.Providers["opencode-go"]; ok {
		t.Error("指定していない既定プロファイル opencode-go が補われています")
	}
	if len(cfg.Providers) != 1 {
		t.Errorf("providers 数 = %d, want 1", len(cfg.Providers))
	}
	if want := filepath.Join(home, "data", "freeman.sqlite"); cfg.DB.Path != want {
		t.Errorf("db.path = %q, want %q", cfg.DB.Path, want)
	}
	if want := filepath.Join(home, "log"); cfg.Log.Dir != want {
		t.Errorf("log.dir = %q, want %q", cfg.Log.Dir, want)
	}
	if cfg.Agent.MaxDurationMin != 15 {
		t.Errorf("agent.max_duration_m = %d, want 15", cfg.Agent.MaxDurationMin)
	}
	if cfg.Agent.ProgressUpdates {
		t.Error("agent.progress_updates = true, want false")
	}
	if cfg.Agent.BashTimeoutSec != 120 {
		t.Errorf("agent.bash_timeout_s の既定値が失われています: %d", cfg.Agent.BashTimeoutSec)
	}
	if cfg.Limits.MessageMaxRunes != 100 {
		t.Errorf("limits.message_max_runes = %d, want 100", cfg.Limits.MessageMaxRunes)
	}
	if cfg.Limits.AttachmentMaxBytes != 2<<20 {
		t.Errorf("limits.attachment_max_bytes の既定値が失われています: %d", cfg.Limits.AttachmentMaxBytes)
	}
	if strings.Contains(logged, "0600 ではありません") {
		t.Errorf("0600 の設定ファイルで警告が出ています: %s", logged)
	}
}

// TestLoadExistingConfigWithoutDefaultProviderFails は、既存の config.json に
// default_provider のプロファイルが無いと起動できない（既定を補わない）ことを確認する。
func TestLoadExistingConfigWithoutDefaultProviderFails(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"providers": {"openrouter": {"protocol": "openai-chat", "base_url": "https://openrouter.ai/api/v1", "user_agent": "freeman/0.1", "timeout_seconds": 60}}}`, 0o600)
	t.Setenv(EnvHome, home)

	_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("default_provider のプロファイルが無いのに Load が成功しました")
	}
	if !strings.Contains(err.Error(), "default_provider が providers に存在しません") {
		t.Errorf("想定外のエラーです: %s", err)
	}
}

func TestLoadResetsEmptyAllowedHostsToDefaults(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"server": {"allowed_hosts": []}}`, 0o600)

	cfg, _ := loadIn(t, home)
	want := []string{"localhost", "127.0.0.1"}
	if !reflect.DeepEqual(cfg.Server.AllowedHosts, want) {
		t.Errorf("server.allowed_hosts = %v, want 既定値 %v", cfg.Server.AllowedHosts, want)
	}
}

func TestLoadInvalidJSONReportsLineAndColumn(t *testing.T) {
	home := t.TempDir()
	body := "{\n  \"server\": {\n    \"addr\": \"127.0.0.1:8787\",\n  }\n}\n"
	path := writeConfig(t, home, body, 0o600)

	t.Setenv(EnvHome, home)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	_, err := Load(logger)
	if err == nil {
		t.Fatal("不正な JSON で Load が成功しました")
	}
	message := err.Error()
	if !strings.Contains(message, "4 行 3 列") {
		t.Errorf("エラーに行・列が含まれていません: %s", message)
	}
	if !strings.Contains(message, "解析に失敗しました") {
		t.Errorf("エラーに解析失敗の文言がありません: %s", message)
	}

	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("設定ファイルの読み込みに失敗しました: %v", readErr)
	}
	if string(after) != body {
		t.Error("不正な JSON の設定ファイルが上書きされました")
	}
}

func TestLoadTypeErrorReportsPosition(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, "{\"server\": {\"addr\": 1}}", 0o600)

	t.Setenv(EnvHome, home)
	_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("型不正で Load が成功しました")
	}
	// 行はテスト用の基本設定を埋めた後の位置になるため、列だけ確認する。
	if !strings.Contains(err.Error(), " 13 列") {
		t.Errorf("型エラーに行・列が含まれていません: %s", err)
	}
}

func TestLoadWarnsInsecurePermissionsWithoutLoggingAPIKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows の FileMode は読み取り専用属性しか表さず、0600 の検査は行わない")
	}
	home := t.TempDir()
	const apiKey = "sk-test-secret-value"
	// 既定プロファイルは既存ファイルに補われないため、必要な項目を書く。
	writeConfig(t, home, `{"providers": {"opencode-go": {"protocol": "openai-chat", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 60, "api_key": "`+apiKey+`"}}}`, 0o644)

	t.Setenv(EnvHome, home)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	cfg, err := Load(logger)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Providers["opencode-go"].APIKey != apiKey {
		t.Error("api_key が読み込まれていません")
	}

	logged := buf.String()
	if !strings.Contains(logged, "0600 ではありません") {
		t.Errorf("権限警告がありません: %s", logged)
	}
	if !strings.Contains(logged, filepath.Join(home, ConfigFileName)) {
		t.Errorf("警告にパスがありません: %s", logged)
	}
	if strings.Contains(logged, apiKey) {
		t.Error("ログに API キーが含まれています")
	}
}

func TestLoadRejectsUnknownDefaultProvider(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"default_provider": "missing", "providers": {}}`, 0o600)

	t.Setenv(EnvHome, home)
	_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("存在しない default_provider で Load が成功しました")
	}
	if !strings.Contains(err.Error(), "default_provider") {
		t.Errorf("エラーに default_provider が含まれていません: %s", err)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "addr", body: `{"server": {"addr": "localhost"}}`, want: "server.addr"},
		{name: "shutdown_timeout_sec", body: `{"server": {"shutdown_timeout_sec": -1}}`, want: "shutdown_timeout_sec"},
		{name: "max_concurrent_runs", body: `{"server": {"max_concurrent_runs": -1}}`, want: "max_concurrent_runs"},
		{name: "base_path", body: `{"server": {"base_path": "/A"}}`, want: "base_path"},
		{name: "protocol", body: `{"providers": {"opencode-go": {"protocol": "responses"}}}`, want: "protocol"},
		{name: "db.path", body: `{"db": {"path": ""}}`, want: "db.path"},
		{name: "message_max_runes", body: `{"limits": {"message_max_runes": -1}}`, want: "message_max_runes"},
		{name: "agent.max_duration_m", body: `{"agent": {"max_duration_m": -1}}`, want: "agent.max_duration_m"},
		{name: "agent.max_duration_m overflow", body: `{"agent": {"max_duration_m": 10081}}`, want: "agent.max_duration_m"},
		{name: "subagent.max_duration_m", body: `{"subagent": {"max_duration_m": -1}}`, want: "subagent.max_duration_m"},
		{name: "subagent.max_duration_m overflow", body: `{"subagent": {"max_duration_m": 10081}}`, want: "subagent.max_duration_m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			writeConfig(t, home, tt.body, 0o600)
			t.Setenv(EnvHome, home)
			_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
			if err == nil {
				t.Fatalf("不正値 %s で Load が成功しました", tt.name)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("エラーに %q が含まれていません: %s", tt.want, err)
			}
		})
	}
}

// TestSaveEncryptsAPITokenAndLoadDecrypts は api_token が暗号化保存され復号できることを確認する。
func TestSaveEncryptsAPITokenAndLoadDecrypts(t *testing.T) {
	home := t.TempDir()
	cfg, _ := loadIn(t, home)

	const token = "0123456789abcdef0123456789abcdef0123456789abcdef"
	cfg.Server.APIToken = token
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}

	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("設定ファイルの読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), token) {
		t.Error("config.json に api_token が平文で保存されています")
	}
	if !strings.Contains(string(data), `"api_token": "enc:v1:`) {
		t.Errorf("config.json に api_token の暗号文がありません: %s", data)
	}

	reloaded, _ := loadIn(t, home)
	if got := reloaded.Server.APIToken; got != token {
		t.Errorf("再読み込みした api_token = %q, want 設定値", got)
	}
	// api_token 用途の暗号文は既存 AAD では復号できない。
	cipher, err := secret.Load(home)
	if err != nil {
		t.Fatalf("Load(鍵) に失敗しました: %v", err)
	}
	var raw struct {
		Server struct {
			APIToken string `json:"api_token"`
		} `json:"server"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("config.json の解析に失敗しました: %v", err)
	}
	if _, err := cipher.Decrypt(raw.Server.APIToken); err == nil {
		t.Error("api_token の暗号文を既存 AAD（Decrypt）で復号できています")
	}
}

// TestLoadRejectsShortAPIToken は 32 文字未満の api_token を起動時エラーにすることを確認する。
func TestLoadRejectsShortAPIToken(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"server": {"api_token": "short-token"}}`, 0o600)
	t.Setenv(EnvHome, home)
	_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("短い api_token で Load が成功しました")
	}
	if !strings.Contains(err.Error(), "api_token") {
		t.Errorf("エラーに api_token が含まれていません: %s", err)
	}
	if strings.Contains(err.Error(), "short-token") {
		t.Errorf("エラーにトークン値が漏れています: %s", err)
	}
}

// TestResolveAPIToken は環境変数の優先と短い値のエラーを確認する。
func TestResolveAPIToken(t *testing.T) {
	const configToken = "config-token-value-0123456789abcdef"
	const envToken = "env-token-value-0123456789abcdef01"

	cfg := &Config{}
	cfg.Server.APIToken = configToken

	t.Setenv(EnvAPIToken, "")
	if got, err := cfg.ResolveAPIToken(); err != nil || got != configToken {
		t.Errorf("設定値のみ = %q, %v", got, err)
	}
	t.Setenv(EnvAPIToken, envToken)
	if got, err := cfg.ResolveAPIToken(); err != nil || got != envToken {
		t.Errorf("環境変数優先 = %q, %v", got, err)
	}
	t.Setenv(EnvAPIToken, "short")
	if _, err := cfg.ResolveAPIToken(); err == nil {
		t.Error("短い環境変数でエラーになっていません")
	} else if strings.Contains(err.Error(), "short") {
		t.Errorf("エラーにトークンが漏れています: %s", err)
	}

	short := &Config{}
	short.Server.APIToken = "short-token"
	t.Setenv(EnvAPIToken, "")
	if _, err := short.ResolveAPIToken(); err == nil {
		t.Error("短い設定値でエラーになっていません")
	}
}

// TestResolveAPITokenSource は由来フラグと空白整理・文字数判定を確認する。
func TestResolveAPITokenSource(t *testing.T) {
	const configToken = "config-token-value-0123456789abcdef"
	const envToken = "env-token-value-0123456789abcdef01"

	// 環境変数ありは fromEnv=true。
	cfg := &Config{}
	cfg.Server.APIToken = configToken
	t.Setenv(EnvAPIToken, "  "+envToken+"  ")
	if got, fromEnv, err := cfg.ResolveAPITokenSource(); err != nil || got != envToken || !fromEnv {
		t.Errorf("環境変数（空白付き） = %q, fromEnv=%v, %v", got, fromEnv, err)
	}
	// 空白のみの環境変数は未設定として設定値へ戻る。
	t.Setenv(EnvAPIToken, "   ")
	if got, fromEnv, err := cfg.ResolveAPITokenSource(); err != nil || got != configToken || fromEnv {
		t.Errorf("空白のみ環境変数 = %q, fromEnv=%v, %v", got, fromEnv, err)
	}
	// 設定値の前後空白も取り除く。
	spaced := &Config{}
	spaced.Server.APIToken = "  " + configToken + "  "
	t.Setenv(EnvAPIToken, "")
	if got, fromEnv, err := spaced.ResolveAPITokenSource(); err != nil || got != configToken || fromEnv {
		t.Errorf("設定値の空白 = %q, fromEnv=%v, %v", got, fromEnv, err)
	}
	// 多バイト文字は Rune 数で判定する（11 文字 × 3 バイト = 33 バイトでも 32 文字未満はエラー）。
	mb := &Config{}
	t.Setenv(EnvAPIToken, strings.Repeat("あ", 11))
	if _, _, err := mb.ResolveAPITokenSource(); err == nil {
		t.Error("多バイト 11 文字でエラーになっていません")
	}
	t.Setenv(EnvAPIToken, strings.Repeat("あ", 32))
	if got, fromEnv, err := mb.ResolveAPITokenSource(); err != nil || got != strings.Repeat("あ", 32) || !fromEnv {
		t.Errorf("多バイト 32 文字 = %q, fromEnv=%v, %v", got, fromEnv, err)
	}
}

func TestHomeDefaultsToUserHome(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv(EnvHome, "")
	testutil.SetUserHome(t, userHome)

	got, err := Home()
	if err != nil {
		t.Fatalf("Home が失敗しました: %v", err)
	}
	want := filepath.Join(userHome, DefaultHomeDirName)
	if got != want {
		t.Errorf("Home() = %q, want %q", got, want)
	}
}

func TestSaveEncryptsAPIKeyAndLoadDecrypts(t *testing.T) {
	home := t.TempDir()
	cfg, _ := loadIn(t, home)

	const apiKey = "sk-test-secret-value"
	profile := cfg.Providers["openrouter"]
	profile.APIKey = apiKey
	cfg.Providers["openrouter"] = profile

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}

	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("設定ファイルの読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), apiKey) {
		t.Error("config.json に API キーが平文で保存されています")
	}
	if !strings.Contains(string(data), "enc:v1:") {
		t.Errorf("config.json に暗号文がありません: %s", data)
	}
	testutil.AssertFileMode(t, cfg.ConfigPath, 0o600)

	reloaded, _ := loadIn(t, home)
	if got := reloaded.Providers["openrouter"].APIKey; got != apiKey {
		t.Errorf("再読み込みした api_key = %q, want %q", got, apiKey)
	}
}

func TestSaveWithoutAPIKeysDoesNotCreateKey(t *testing.T) {
	home := t.TempDir()
	cfg, _ := loadIn(t, home)
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, secret.KeyFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("API キーが無いのに暗号化鍵が作成されています: %v", err)
	}
}

// savedModelOverrides は保存済み config.json の model_overrides を汎用の形で返す。
func savedModelOverrides(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("設定ファイルの読み込みに失敗しました: %v", err)
	}
	var decoded struct {
		ModelOverrides map[string]any `json:"model_overrides"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("設定ファイルの解析に失敗しました: %v", err)
	}
	return decoded.ModelOverrides
}

// TestSaveAndLoadRoundTripsModelOverrides は、model_overrides の保存 → 読込が
// 単価を含めて一致することを確認する。
//
// pricing は空でも常に出力する（omitempty を付けない）。旧ファイルとの互換は
// TestLoadAcceptsConfigWithoutPricing で確認する。
func TestSaveAndLoadRoundTripsModelOverrides(t *testing.T) {
	home := t.TempDir()
	cfg, _ := loadIn(t, home)

	want := map[string]ModelOverride{
		"anthropic/claude-sonnet-4.5": {
			ContextWindow: 200000,
			Pricing:       Pricing{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15},
		},
		"local/context-only": {ContextWindow: 131072},
	}
	cfg.ModelOverrides = want
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save に失敗しました: %v", err)
	}

	saved := savedModelOverrides(t, cfg.ConfigPath)
	for name := range want {
		entry, ok := saved[name].(map[string]any)
		if !ok {
			t.Fatalf("model_overrides.%s が保存されていません: %v", name, saved)
		}
		if _, ok := entry["pricing"]; !ok {
			t.Errorf("model_overrides.%s.pricing が保存されていません: %v", name, entry)
		}
	}

	reloaded, _ := loadIn(t, home)
	if !reflect.DeepEqual(reloaded.ModelOverrides, want) {
		t.Errorf("再読み込みした model_overrides = %#v, want %#v", reloaded.ModelOverrides, want)
	}
}

// TestLoadAcceptsConfigWithoutPricing は、pricing を書いていない旧形式の
// config.json を読めること（ゼロ単価として扱うこと）を確認する。
func TestLoadAcceptsConfigWithoutPricing(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"model_overrides": {"kimi-k3": {"context_window": 262144}}}`, 0o600)

	cfg, _ := loadIn(t, home)
	override, ok := cfg.ModelOverrides["kimi-k3"]
	if !ok {
		t.Fatalf("model_overrides.kimi-k3 が読み込まれていません: %v", cfg.ModelOverrides)
	}
	if override.ContextWindow != 262144 {
		t.Errorf("context_window = %d, want 262144", override.ContextWindow)
	}
	if override.Pricing != (Pricing{}) {
		t.Errorf("pricing = %+v, want ゼロ値", override.Pricing)
	}
}

// TestModelOverrideJSONShape は model_overrides の要素の JSON 形を固定する。
//
// pricing は単価が未設定でも出力する（omitempty を付けない）。
// 空の pricing を出力しない形へ変えると、保存ファイルの形が変わるためここで検出する。
func TestModelOverrideJSONShape(t *testing.T) {
	tests := []struct {
		name  string
		value ModelOverride
		want  string
	}{
		{
			name:  "文脈長だけ",
			value: ModelOverride{ContextWindow: 200000},
			want:  `{"context_window":200000,"pricing":{"input":0,"cached_input":0,"cache_write":0,"output":0}}`,
		},
		{
			name:  "単価あり",
			value: ModelOverride{ContextWindow: 200000, Pricing: Pricing{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}},
			want:  `{"context_window":200000,"pricing":{"input":3,"cached_input":0.3,"cache_write":3.75,"output":15}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data, err := json.Marshal(test.value)
			if err != nil {
				t.Fatalf("JSON 変換に失敗しました: %v", err)
			}
			if string(data) != test.want {
				t.Errorf("JSON = %s, want %s", data, test.want)
			}
		})
	}
}

// TestMCPMaxMessageBytesDefaults は mcp.max_message_bytes の既定値と 0 の補完を固定する（R-MCP-14）。
func TestMCPMaxMessageBytesDefaults(t *testing.T) {
	if got := Defaults(t.TempDir()).MCP.MaxMessageBytes; got != DefaultMCPMaxMessageBytes {
		t.Errorf("Defaults の mcp.max_message_bytes = %d, want %d", got, DefaultMCPMaxMessageBytes)
	}

	home := t.TempDir()
	writeConfig(t, home, `{}`, 0o600)
	cfg, _ := loadIn(t, home)
	if got := cfg.MCP.MaxMessageBytes; got != DefaultMCPMaxMessageBytes {
		t.Errorf("未指定の mcp.max_message_bytes = %d, want %d", got, DefaultMCPMaxMessageBytes)
	}

	// 明示した 0 も既定値に補完される（既存キーと同じ扱い）。
	writeConfig(t, home, `{"mcp": {"max_message_bytes": 0}}`, 0o600)
	cfg, _ = loadIn(t, home)
	if got := cfg.MCP.MaxMessageBytes; got != DefaultMCPMaxMessageBytes {
		t.Errorf("0 の mcp.max_message_bytes = %d, want %d", got, DefaultMCPMaxMessageBytes)
	}

	// 既定値と違う値はそのまま使う。
	writeConfig(t, home, `{"mcp": {"max_message_bytes": 67108864}}`, 0o600)
	cfg, _ = loadIn(t, home)
	if got := cfg.MCP.MaxMessageBytes; got != 64<<20 {
		t.Errorf("指定した mcp.max_message_bytes = %d, want %d", got, 64<<20)
	}

	// /options の表示用の ReadMCP でも 0 は既定値に補完される。
	path := writeConfig(t, home, `{"mcp": {"max_message_bytes": 0}}`, 0o600)
	mcpConfig, err := ReadMCP(path)
	if err != nil {
		t.Fatalf("ReadMCP が失敗しました: %v", err)
	}
	if got := mcpConfig.MaxMessageBytes; got != DefaultMCPMaxMessageBytes {
		t.Errorf("ReadMCP の mcp.max_message_bytes = %d, want %d", got, DefaultMCPMaxMessageBytes)
	}
}

// TestMCPMaxMessageBytesValidation は下限（64KiB）未満と負値を設定エラーにする（R-MCP-14）。
func TestMCPMaxMessageBytesValidation(t *testing.T) {
	for _, value := range []int{-1, 1, MinMCPMaxMessageBytes - 1} {
		t.Run(strconv.Itoa(value), func(t *testing.T) {
			home := t.TempDir()
			writeConfig(t, home, `{"mcp": {"max_message_bytes": `+strconv.Itoa(value)+`}}`, 0o600)
			t.Setenv(EnvHome, home)
			_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
			if err == nil {
				t.Fatalf("mcp.max_message_bytes = %d で Load が成功しました", value)
			}
			if want := "mcp.max_message_bytes は " + strconv.Itoa(MinMCPMaxMessageBytes) + " 以上で指定してください"; !strings.Contains(err.Error(), want) {
				t.Errorf("エラーに %q が含まれていません: %s", want, err)
			}
		})
	}
}

// TestMCPMaxCallsPerTurnDefaults は mcp.max_calls_per_turn の既定値（0 = 無制限）と、
// 指定した値の扱いを固定する（R-MCP-17）。
func TestMCPMaxCallsPerTurnDefaults(t *testing.T) {
	if got := Defaults(t.TempDir()).MCP.MaxCallsPerTurn; got != DefaultMCPMaxCallsPerTurn {
		t.Errorf("Defaults の mcp.max_calls_per_turn = %d, want %d", got, DefaultMCPMaxCallsPerTurn)
	}

	home := t.TempDir()
	// 未指定は無制限（0）のまま。既存の運用の振る舞いを変えない。
	writeConfig(t, home, `{}`, 0o600)
	cfg, _ := loadIn(t, home)
	if got := cfg.MCP.MaxCallsPerTurn; got != 0 {
		t.Errorf("未指定の mcp.max_calls_per_turn = %d, want 0（無制限）", got)
	}

	writeConfig(t, home, `{"mcp": {"max_calls_per_turn": 3}}`, 0o600)
	cfg, _ = loadIn(t, home)
	if got := cfg.MCP.MaxCallsPerTurn; got != 3 {
		t.Errorf("指定した mcp.max_calls_per_turn = %d, want 3", got)
	}

	// /options の表示用の ReadMCP も同じ値を返す。
	path := writeConfig(t, home, `{"mcp": {"max_calls_per_turn": 3}}`, 0o600)
	mcpConfig, err := ReadMCP(path)
	if err != nil {
		t.Fatalf("ReadMCP が失敗しました: %v", err)
	}
	if got := mcpConfig.MaxCallsPerTurn; got != 3 {
		t.Errorf("ReadMCP の mcp.max_calls_per_turn = %d, want 3", got)
	}
}

// TestMCPMaxCallsPerTurnValidation は負値を設定エラーにする（R-MCP-17）。
//
// 0 は無制限として有効なので、負値だけを拒む。
func TestMCPMaxCallsPerTurnValidation(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, `{"mcp": {"max_calls_per_turn": -1}}`, 0o600)
	t.Setenv(EnvHome, home)
	_, err := Load(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil {
		t.Fatal("mcp.max_calls_per_turn = -1 で Load が成功しました")
	}
	if want := "mcp.max_calls_per_turn は 0（無制限）以上で指定してください"; !strings.Contains(err.Error(), want) {
		t.Errorf("エラーに %q が含まれていません: %s", want, err)
	}
}

// TestMCPDisableStandaloneSSEDefaults は mcp.disable_standalone_sse の既定値（true）と、
// false を明示したときの扱いを固定する（D-MCP-10）。
//
// 既定 true の bool は Defaults が持ち、未指定なら Unmarshal がそのまま残す。
// mergeDefaults で補うと明示した false が潰れるため、そこでこのキーには触らない。
func TestMCPDisableStandaloneSSEDefaults(t *testing.T) {
	if got := Defaults(t.TempDir()).MCP.DisableStandaloneSSE; !got {
		t.Error("Defaults の mcp.disable_standalone_sse = false, want true")
	}

	home := t.TempDir()
	t.Run("未指定は既定の true", func(t *testing.T) {
		writeConfig(t, home, `{}`, 0o600)
		cfg, _ := loadIn(t, home)
		if !cfg.MCP.DisableStandaloneSSE {
			t.Error("未指定の mcp.disable_standalone_sse = false, want true")
		}
	})

	t.Run("明示した false は潰されない", func(t *testing.T) {
		writeConfig(t, home, `{"mcp": {"disable_standalone_sse": false}}`, 0o600)
		cfg, _ := loadIn(t, home)
		if cfg.MCP.DisableStandaloneSSE {
			t.Error("明示した false が true に戻されました（mergeDefaults で補っていないか）")
		}
	})

	t.Run("ReadMCP も同じ扱い", func(t *testing.T) {
		path := writeConfig(t, home, `{"mcp": {"disable_standalone_sse": false}}`, 0o600)
		mcpConfig, err := ReadMCP(path)
		if err != nil {
			t.Fatalf("ReadMCP が失敗しました: %v", err)
		}
		if mcpConfig.DisableStandaloneSSE {
			t.Error("ReadMCP の mcp.disable_standalone_sse = true, want false")
		}
	})
}

// TestValidateStreamRetryPatterns はストリーム内エラー判定パターンの検証規則を確認する。
func TestValidateStreamRetryPatterns(t *testing.T) {
	home := t.TempDir()

	t.Run("正常な設定は読み込める", func(t *testing.T) {
		writeConfig(t, home, `{"agent":{"stream_retryable_patterns":["overloaded"],"stream_non_retryable_patterns":["billing"]}}`, 0o600)
		cfg, _ := loadIn(t, home)
		if !reflect.DeepEqual(cfg.Agent.StreamRetryablePatterns, []string{"overloaded"}) {
			t.Errorf("stream_retryable_patterns = %v", cfg.Agent.StreamRetryablePatterns)
		}
		if !reflect.DeepEqual(cfg.Agent.StreamNonRetryablePatterns, []string{"billing"}) {
			t.Errorf("stream_non_retryable_patterns = %v", cfg.Agent.StreamNonRetryablePatterns)
		}
	})

	t.Run("空要素はエラー", func(t *testing.T) {
		writeConfig(t, home, `{"agent":{"stream_retryable_patterns":["   "]}}`, 0o600)
		if _, err := LoadWithOptions(nil, LoadOptions{Home: home}); err == nil {
			t.Error("空白のみのパターンがエラーになりませんでした")
		}
	})

	t.Run("長すぎるパターンはエラー", func(t *testing.T) {
		tooLong := strings.Repeat("a", MaxStreamRetryPatternRunes+1)
		writeConfig(t, home, `{"agent":{"stream_non_retryable_patterns":["`+tooLong+`"]}}`, 0o600)
		if _, err := LoadWithOptions(nil, LoadOptions{Home: home}); err == nil {
			t.Error("上限超えのパターンがエラーになりませんでした")
		}
	})

	t.Run("件数超過はエラー", func(t *testing.T) {
		items := make([]string, MaxStreamRetryPatterns+1)
		for i := range items {
			items[i] = `"p"`
		}
		writeConfig(t, home, `{"agent":{"stream_retryable_patterns":[`+strings.Join(items, ",")+`]}}`, 0o600)
		if _, err := LoadWithOptions(nil, LoadOptions{Home: home}); err == nil {
			t.Error("上限件数超えがエラーになりませんでした")
		}
	})
}
