// Package config は $FREEMAN_HOME/config.json の読み込み・既定値の生成・検証を担う。
//
// FREEMAN_HOME が未設定なら ~/.freeman を使う。設定ファイルが存在しない場合は
// 既定設定を 0600 で生成する。既存ファイルの権限が 0600 でなければ警告だけを出し、
// 読み込みは継続する（API キーを含むため 0600 を推奨する）。
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"freeman/internal/basepath"
	"freeman/internal/i18n"
	"freeman/internal/reasoning"
	"freeman/internal/secret"
	"freeman/internal/shell"
)

// 環境変数とファイル名。
const (
	// EnvHome は Freeman の保存先を変える環境変数。
	EnvHome = "FREEMAN_HOME"
	// EnvAPIToken は非同期 HTTP API トークンの上書きに使う環境変数（設定値より優先）。
	EnvAPIToken = "FREEMAN_API_TOKEN"
	// MinAPITokenLength は API トークンの最小長。
	MinAPITokenLength = 32
	// ConfigFileName は保存先に置く設定ファイル名。
	ConfigFileName = "config.json"
	// DefaultHomeDirName は FREEMAN_HOME 未設定時のホーム配下のディレクトリ名。
	DefaultHomeDirName = ".freeman"
	// DefaultProviderName は既定プロファイル名。
	DefaultProviderName = "opencode-go"
	// DefaultUserAgent はプロバイダへ名乗る User-Agent。
	DefaultUserAgent = "freeman/0.1"
	// configFileMode は config.json の推奨権限。
	configFileMode fs.FileMode = 0o600
	// homeDirMode は FREEMAN_HOME の作成時の権限。
	homeDirMode fs.FileMode = 0o700
	// DefaultMCPTimeoutMS は MCP の initialize / tools/list の既定タイムアウト（§12.4）。
	// 初回の npx はパッケージ取得に数十秒かかるため 60 秒を既定にする。
	DefaultMCPTimeoutMS = 60000
	// DefaultMCPCallTimeoutMS は MCP の tools/call 1 回の既定タイムアウト（§12.4）。
	DefaultMCPCallTimeoutMS = 120000
	// DefaultMCPMaxTools は全サーバ合計で公開するツール数の既定上限（§12.4）。
	DefaultMCPMaxTools = 128
	// DefaultMCPMaxMessageBytes は MCP の受信上限（1 フレーム / 1 SSE イベント /
	// HTTP の JSON 応答本文）の既定値（R-MCP-14）。SDK の既定と同じ 16MiB で、
	// fullPage のスクリーンショット（実測の最大で約 2.57MB）を 1 フレームで運べる。
	DefaultMCPMaxMessageBytes = 16 << 20
	// MinMCPMaxMessageBytes は mcp.max_message_bytes の下限（R-MCP-14）。
	MinMCPMaxMessageBytes = 64 << 10
	// DefaultMCPMaxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の既定上限（R-MCP-17）。
	// 0 は無制限。既存運用の振る舞いを変えないため既定は 0 にする（計画書 §8）。
	DefaultMCPMaxCallsPerTurn = 0
	// DefaultToolsSearchMaxResults は tools.search.max_results の既定値。
	DefaultToolsSearchMaxResults = 8
	// MaxToolsSearchResults は tools.search.max_results の上限（§13.3.1）。
	MaxToolsSearchResults = 20
	// DefaultToolsSearchDetailSchemaMaxChars は tools.search.detail_schema_max_chars の既定値。
	DefaultToolsSearchDetailSchemaMaxChars = 4000
	// MaxToolsAlwaysPublic は tools.search.always_public の上限（R-TS-10）。
	MaxToolsAlwaysPublic = 8
	// MaxSubagentPresets は subagent.presets の上限（R-SUB-2a）。
	MaxSubagentPresets = 16
	// MaxSubagentPresetNameRunes はプリセット名の上限（R-SUB-2a）。
	MaxSubagentPresetNameRunes = 40
	// MaxSubagentPresetDescriptionRunes はプリセットの用途説明の上限（R-SUB-2a）。
	MaxSubagentPresetDescriptionRunes = 200
	// MaxDurationMinLimit は agent / subagent の実行時間上限（分）の最大値（1週間）。
	// time.Duration 変換時のナノ秒オーバーフローを防ぐ。
	MaxDurationMinLimit = 10080
	// MaxStreamRetryPatterns はストリーム内エラー判定パターンの上限件数。
	MaxStreamRetryPatterns = 64
	// MaxStreamRetryPatternRunes はストリーム内エラー判定パターン 1 件の上限文字数。
	MaxStreamRetryPatternRunes = 200
	// DefaultSessionRetentionMaxPerCWD は session_retention.max_sessions_per_cwd の既定値。
	// cwd ごとに保持する通常セッション（root・非一時）の最大件数。0 は無効（件数無制限）。
	DefaultSessionRetentionMaxPerCWD = 50
	// DefaultSessionMenuMaxPerCWD は session_menu.max_per_cwd の既定値。
	// ヘッダーの既存セッションメニューに出す cwd ごとの最大件数。
	DefaultSessionMenuMaxPerCWD = 10
	// DefaultTrashRetentionDays は session_retention.trash_retention_days の既定値。
	// ゴミ箱に入れてから自動で物理削除するまでの日数。0 は無効（自動物理削除なし）。
	DefaultTrashRetentionDays = 30
)

// Config は config.json の内容。
type Config struct {
	Server           ServerConfig              `json:"server"`
	UI               UIConfig                  `json:"ui"`
	DefaultProvider  string                    `json:"default_provider"`
	Providers        map[string]ProviderConfig `json:"providers"`
	DB               DBConfig                  `json:"db"`
	ModelOverrides   map[string]ModelOverride  `json:"model_overrides,omitempty"`
	Agent            AgentConfig               `json:"agent"`
	Log              LogConfig                 `json:"log"`
	Limits           LimitsConfig              `json:"limits"`
	MCP              MCPConfig                 `json:"mcp"`
	Tools            ToolsConfig               `json:"tools"`
	Subagent         SubagentConfig            `json:"subagent"`
	SessionRetention SessionRetentionConfig    `json:"session_retention"`
	SessionMenu      SessionMenuConfig         `json:"session_menu"`

	// Home は FREEMAN_HOME の解決結果。JSON には含めない。
	Home string `json:"-"`
	// ConfigPath は読み込んだ（または生成した）設定ファイルの絶対パス。
	ConfigPath string `json:"-"`
}

// UIConfig は UI の表示設定。
type UIConfig struct {
	// Locale は表示言語（"ja" / "en"）。空文字は既存設定の後方互換で "ja" として扱う。
	Locale string `json:"locale"`
}

// ServerConfig は HTTP サーバ設定。
type ServerConfig struct {
	Addr               string   `json:"addr"`
	BasePath           string   `json:"base_path"`
	AllowedHosts       []string `json:"allowed_hosts"`
	OpenBrowser        bool     `json:"open_browser"`
	ShutdownTimeoutSec int      `json:"shutdown_timeout_sec"`
	MaxConcurrentRuns  int      `json:"max_concurrent_runs"`
	// APIToken は非同期 HTTP API の Bearer トークン。保存時は enc:v1: 暗号化する。
	APIToken string `json:"api_token,omitempty"`
}

// ProviderConfig は OpenAI 互換プロファイルの設定。
type ProviderConfig struct {
	Protocol       string            `json:"protocol"`
	BaseURL        string            `json:"base_url"`
	ModelsURL      string            `json:"models_url,omitempty"`
	APIKey         string            `json:"api_key"`
	APIKeyEnv      string            `json:"api_key_env"`
	DefaultModel   string            `json:"default_model"`
	SessionHeader  string            `json:"session_header,omitempty"`
	UserAgent      string            `json:"user_agent"`
	Headers        map[string]string `json:"headers,omitempty"`
	RequestExtra   map[string]any    `json:"request_extra,omitempty"`
	DebugLog       bool              `json:"debug_log"`
	TimeoutSeconds int               `json:"timeout_seconds"`
}

// DBConfig は SQLite の保存先設定。
type DBConfig struct {
	Path string `json:"path"`
}

// ModelOverride はモデル別の文脈長・単価。
type ModelOverride struct {
	ContextWindow int     `json:"context_window,omitempty"`
	Pricing       Pricing `json:"pricing"`
}

// Pricing は 100 万トークンあたりの単価（USD）。
type Pricing struct {
	Input       float64 `json:"input"`
	CachedInput float64 `json:"cached_input"`
	CacheWrite  float64 `json:"cache_write"`
	Output      float64 `json:"output"`
}

// AgentSessionConfig はセッション開始時にスナップショットへ保存するエージェント設定。
//
// ライブ反映が必要な max_duration_m は AgentConfig 側にのみ置き、
// スナップショット型・JSON の両方から型レベルで除外する。
type AgentSessionConfig struct {
	ReasoningEffort    string  `json:"reasoning_effort"`
	BashTimeoutSec     int     `json:"bash_timeout_s"`
	ToolOutputMaxChars int     `json:"tool_output_max_chars"`
	MaxCostUSD         float64 `json:"max_cost_usd"`
	ProgressUpdates    bool    `json:"progress_updates"`
	// Shell は bash ツールが使うシェル。空なら OS の既定（Unix は bash、
	// Windows は Git Bash があればそれ、無ければ cmd）。
	// "bash" / "cmd" / "powershell" / "pwsh" か実行ファイルのフルパスを指定する。
	Shell string `json:"shell,omitempty"`
	// SystemPromptAppend は組み込みプロンプトの末尾へ追記する本文。空なら追記しない。
	SystemPromptAppend string `json:"system_prompt_append,omitempty"`
	// Compaction は古いツール結果を省略してコンテキストを圧縮する設定（R-AGT-11）。
	Compaction          CompactionConfig `json:"compaction"`
	RequestMaxRetries   int              `json:"request_max_retries"`
	StreamMaxRetries    int              `json:"stream_max_retries"`
	StreamIdleTimeoutMS int              `json:"stream_idle_timeout_ms"`
	// StreamRetryablePatterns はストリーム内エラーを再試行可能と判定する文言
	// （部分一致・小文字比較）。空なら既定値を使い、指定時は既定値を置き換える。
	StreamRetryablePatterns []string `json:"stream_retryable_patterns,omitempty"`
	// StreamNonRetryablePatterns は再試行しない確定的な文言。再試行パターンより優先する。
	// 指定時は既定の除外パターンへ追記される。
	StreamNonRetryablePatterns []string `json:"stream_non_retryable_patterns,omitempty"`
}

// AgentConfig はエージェントの実行設定。
type AgentConfig struct {
	AgentSessionConfig
	// MaxDurationMin は 1 ターンの実行時間上限（分）。0 は無制限。
	// スナップショットには含めず、実行時の境界チェックごとにライブ値を読む。
	MaxDurationMin int `json:"max_duration_m"`
}

// CompactionConfig はコンパクション設定（R-AGT-11）。
//
// 平時はターン先頭で直近 KeepRecentTokens より前のツール結果を定型文へ置き換える。
// ターン中も直近コンテキストが閾値を超えた場合は緊急コンパクションを実行する。
// system・tools・初回ユーザーメッセージは触らないため、キャッシュ対象プレフィックスは
// 変わらない（R-CCH-1）。
type CompactionConfig struct {
	Enabled          bool `json:"enabled"`
	ThresholdTokens  int  `json:"threshold_tokens,omitempty"`
	ReserveTokens    int  `json:"reserve_tokens"`
	KeepRecentTokens int  `json:"keep_recent_tokens"`
}

// ToolsConfig は tools 節の設定（§13.4）。ツールは常に検索方式（tool_search / tool_invoke）で
// 公開し、MCP の定義は検索索引からだけ辿る。
type ToolsConfig struct {
	// Search は検索の設定。
	Search ToolsSearchConfig `json:"search"`
}

// ToolsSearchConfig は tools.search の設定。
type ToolsSearchConfig struct {
	// MaxResults は tool_search の limit 省略時の返却件数。
	MaxResults int `json:"max_results"`
	// DetailSchemaMaxChars は detail: "full" で返すスキーマの上限（文字数）。
	DetailSchemaMaxChars int `json:"detail_schema_max_chars"`
	// AlwaysPublic は tools 配列に常駐させるツール名。
	AlwaysPublic []string `json:"always_public,omitempty"`
	// Pinned は always_public をセッション開始時に解決した固定定義（D-TS-11）。
	// PinnedResolved が false なら未解決で、ターン開始時に MCP の一覧から解決する。
	Pinned []PinnedTool `json:"pinned,omitempty"`
	// PinnedResolved はセッション開始時の解決を 1 回済ませたことを表す。
	// 解決結果が 0 件でも true にし、2 ターン目以降は再解決しない（P2-4）。
	PinnedResolved bool `json:"pinned_resolved,omitempty"`
}

// PinnedTool は always_public の公開定義を固定した写し（D-TS-11）。
//
// MCP のリフレッシュでツールが消えても、既存セッションの定義と公開集合を
// 変えないためにセッションの config.json へ保存する。
type PinnedTool struct {
	// Name はツール名。
	Name string `json:"name"`
	// Description はモデル向けの説明。
	Description string `json:"description"`
	// Parameters は引数の JSON Schema。
	Parameters json.RawMessage `json:"parameters"`
	// Origin は MCP の由来。
	Origin PinnedOrigin `json:"origin"`
}

// PinnedOrigin は固定したツールの MCP の由来。
type PinnedOrigin struct {
	// Server は MCP サーバ名。
	Server string `json:"server"`
	// Transport は "stdio" または "http"。
	Transport string `json:"transport"`
	// Tool はサーバが返した元のツール名。
	Tool string `json:"tool"`
}

// MCPConfig は MCP サーバ設定（§12.4）。すべて任意キーで、未設定なら MCP ツールは 0 件になる。
type MCPConfig struct {
	// TimeoutMS は initialize と tools/list のタイムアウト（ミリ秒）。
	TimeoutMS int `json:"timeout_ms"`
	// MaxTools は全サーバ合計で公開するツール数の上限。
	MaxTools int `json:"max_tools"`
	// MaxMessageBytes は受信上限（1 フレーム / 1 SSE イベント / HTTP の JSON 応答本文）。
	MaxMessageBytes int `json:"max_message_bytes"`
	// MaxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の上限（R-MCP-17）。
	// 0 は無制限。負値は設定エラー。
	MaxCallsPerTurn int `json:"max_calls_per_turn"`
	// DisableStandaloneSSE は単独 SSE ストリームを張らないかどうか（D-MCP-10）。既定は true。
	// false が明示指定の可能性があるため mergeDefaults では補わない。
	DisableStandaloneSSE bool `json:"disable_standalone_sse"`
	// Servers はサーバ名をキーにしたサーバ定義。
	Servers map[string]MCPServerConfig `json:"servers,omitempty"`
	// CacheFile はツール定義キャッシュの保存先。空なら既定値（$FREEMAN_HOME/mcp/tools.json）。
	CacheFile string `json:"cache_file,omitempty"`
}

// DefaultMCPCacheFile は home を保存先にしたときの既定のキャッシュパスを返す（§12.4）。
func DefaultMCPCacheFile(home string) string {
	return filepath.Join(home, "mcp", "tools.json")
}

// MCPServerConfig は MCP サーバ 1 台の設定。
type MCPServerConfig struct {
	// Transport は "stdio" または "http"（必須）。
	Transport string `json:"transport"`
	// Command / Args は stdio の実行コマンド。
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// Env は子プロセスへ追加する環境変数。値の "${VAR}" は接続時に展開する。
	Env map[string]string `json:"env,omitempty"`
	// Cwd は stdio の作業ディレクトリ。空なら Freeman の起動 cwd（D-MCP-4）。
	Cwd string `json:"cwd,omitempty"`
	// URL は http のエンドポイント。
	URL string `json:"url,omitempty"`
	// Headers は http のリクエストヘッダ。値の "${VAR}" は接続時に展開する。
	Headers map[string]string `json:"headers,omitempty"`
	// Enabled は有効かどうか。未指定なら true（nil のとき既定 true を補う）。
	Enabled *bool `json:"enabled,omitempty"`
	// ToolPrefix はツール名の <prefix>。未設定ならサーバ名で補う。
	ToolPrefix string `json:"tool_prefix,omitempty"`
	// CallTimeoutMS は tools/call 1 回のタイムアウト（ミリ秒）。
	CallTimeoutMS int `json:"call_timeout_ms"`
	// DebugLog はサーバの stderr を debug ログへ流すかどうか。
	DebugLog bool `json:"debug_log"`
}

// IsEnabled はサーバが有効かを返す。未指定（nil）は有効として扱う。
func (s MCPServerConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// ConfigSHA256 は接続条件の指紋を返す（§12.9 の config_sha256）。
//
// 対象は transport / command / args / url / env のキー名 / headers のキー名だけで、
// 環境変数とヘッダの値は秘密情報のため含めない。
func (s MCPServerConfig) ConfigSHA256() string {
	material := strings.Join([]string{
		"transport=" + s.Transport,
		"command=" + s.Command,
		"args=" + strings.Join(s.Args, "\x00"),
		"url=" + s.URL,
		"env=" + strings.Join(slices.Sorted(maps.Keys(s.Env)), "\x00"),
		"headers=" + strings.Join(slices.Sorted(maps.Keys(s.Headers)), "\x00"),
	}, "\n")
	sum := sha256.Sum256([]byte(material))
	return hex.EncodeToString(sum[:])
}

// SubagentPreset は名前付きモデルプリセット（R-SUB-2a）。
type SubagentPreset struct {
	// Name はプリセット名。trim 後 1〜40 ルーンで一意。
	Name string `json:"name"`
	// Provider はプロファイル名。
	Provider string `json:"provider"`
	// Model はモデル ID。
	Model string `json:"model"`
	// ReasoningEffort はプリセットの Thinking Level（例: low / high）。
	// 空なら親セッションの Thinking Level を引き継ぐ。
	// auto は「モデル既定」を明示する選択肢で、親の値とは区別する。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Description は用途説明。trim 後 1〜200 ルーンで、改行・制御文字を含めない。
	Description string `json:"description"`
}

// SubagentSessionConfig はセッション開始時にスナップショットへ保存する subagent 節。
//
// ライブ反映が必要な max_duration_m は SubagentConfig 側にのみ置き、
// スナップショット型・JSON の両方から型レベルで除外する。
type SubagentSessionConfig struct {
	// Enabled は有効かどうか。未指定なら true（nil のとき既定 true を補う）。
	Enabled *bool `json:"enabled,omitempty"`
	// MaxCostUSD は子 1 つのコスト上限。0 は無効。
	MaxCostUSD float64 `json:"max_cost_usd"`
	// CallMaxCostUSD は 1 回の subagent 呼び出し内の全子の合算コスト上限。0 は無効。
	CallMaxCostUSD float64 `json:"call_max_cost_usd"`
	// MaxCallsPerCall は 1 呼び出し内のモデル呼び出し総数の上限。
	MaxCallsPerCall int `json:"max_calls_per_call"`
	// MaxTasks は 1 呼び出しの並列タスク数の上限。
	MaxTasks int `json:"max_tasks"`
	// MaxParallel は 1 呼び出し内の同時実行数。
	MaxParallel int `json:"max_parallel"`
	// MaxConcurrent はプロセス全体の同時子実行数。起動時の値で固定する。
	MaxConcurrent int `json:"max_concurrent"`
	// TaskMaxChars は 1 タスクの指示の上限文字数。
	TaskMaxChars int `json:"task_max_chars"`
	// Presets は名前付きモデルプリセットの一覧。
	Presets []SubagentPreset `json:"presets"`
}

// IsEnabled は subagent 機能が有効かを返す。未指定（nil）は有効として扱う。
func (s SubagentSessionConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// SubagentConfig は subagent 節（§4.7）。すべて任意キーで、未設定なら既定値を使う。
//
// 既定値は Defaults が持ち、loadFile の json.Unmarshal が未指定キーだけを補う。
// mergeDefaults でキー単位のゼロ値埋めはしない（明示した 0 を潰さないため）。
type SubagentConfig struct {
	SubagentSessionConfig
	// MaxDurationMin は子 1 ターンの実行時間上限（分）。0 は無制限、既定は 30。
	// スナップショットには含めず、実行時の境界チェックごとにライブ値を読む。
	MaxDurationMin int `json:"max_duration_m"`
}

// ValidateSubagent は subagent 節を検証する（§4.7）。
//
// 不正な値は既定値へ黙ってフォールバックさせない。オプション画面の保存でも共有する。
func ValidateSubagent(cfg SubagentConfig) error {
	for name, value := range map[string]int{
		"subagent.max_calls_per_call": cfg.MaxCallsPerCall,
		"subagent.max_tasks":          cfg.MaxTasks,
		"subagent.max_parallel":       cfg.MaxParallel,
		"subagent.max_concurrent":     cfg.MaxConcurrent,
		"subagent.task_max_chars":     cfg.TaskMaxChars,
	} {
		if value < 1 {
			return fmt.Errorf("%s は 1 以上で指定してください: %d", name, value)
		}
	}
	if cfg.MaxDurationMin < 0 || cfg.MaxDurationMin > MaxDurationMinLimit {
		return fmt.Errorf("subagent.max_duration_m は 0〜%d で指定してください: %d", MaxDurationMinLimit, cfg.MaxDurationMin)
	}
	if cfg.MaxCostUSD < 0 {
		return fmt.Errorf("subagent.max_cost_usd は 0 以上で指定してください: %f", cfg.MaxCostUSD)
	}
	if cfg.CallMaxCostUSD < 0 {
		return fmt.Errorf("subagent.call_max_cost_usd は 0 以上で指定してください: %f", cfg.CallMaxCostUSD)
	}
	if cfg.MaxParallel > cfg.MaxTasks {
		return fmt.Errorf(
			"subagent.max_parallel は subagent.max_tasks 以下にしてください: max_parallel=%d, max_tasks=%d"+
				"（max_tasks を小さくするときは max_parallel も合わせてください）",
			cfg.MaxParallel, cfg.MaxTasks)
	}
	return ValidateSubagentPresets(cfg.Presets)
}

// ValidateSubagentPresets はプリセット一覧を検証する（R-SUB-2a / §4.7）。
//
// provider の存在とモデルの有効性はここでは検証しない。プロバイダを後から消しても
// 起動できなくならないようにするためで、保存時（オプション画面）と呼び出し時に検証する。
func ValidateSubagentPresets(presets []SubagentPreset) error {
	if len(presets) > MaxSubagentPresets {
		return fmt.Errorf("subagent.presets は %d 件以下で指定してください: %d",
			MaxSubagentPresets, len(presets))
	}
	seen := make(map[string]struct{}, len(presets))
	for index, preset := range presets {
		position := index + 1
		name := strings.TrimSpace(preset.Name)
		if name == "" {
			return fmt.Errorf("subagent.presets の %d 件目の名前が空です", position)
		}
		if utf8.RuneCountInString(name) > MaxSubagentPresetNameRunes {
			return fmt.Errorf("subagent.presets の %d 件目の名前は %d 文字以内にしてください: %s",
				position, MaxSubagentPresetNameRunes, name)
		}
		if hasControlRune(name) {
			return fmt.Errorf("subagent.presets の %d 件目の名前に制御文字を含められません", position)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("subagent.presets の名前が重複しています: %s", name)
		}
		seen[name] = struct{}{}
		if strings.TrimSpace(preset.Provider) == "" {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の provider が空です", position, name)
		}
		if strings.TrimSpace(preset.Model) == "" {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の model が空です", position, name)
		}
		if effort := strings.TrimSpace(preset.ReasoningEffort); effort != "" && !validReasoningEffort(effort) {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の reasoning_effort が不正です: %s", position, name, effort)
		}
		description := strings.TrimSpace(preset.Description)
		if description == "" {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の description が空です（用途説明は必須です）",
				position, name)
		}
		if utf8.RuneCountInString(description) > MaxSubagentPresetDescriptionRunes {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の description は %d 文字以内にしてください",
				position, name, MaxSubagentPresetDescriptionRunes)
		}
		if hasControlRune(description) {
			return fmt.Errorf("subagent.presets の %d 件目（%s）の description に改行・制御文字を含められません",
				position, name)
		}
	}
	return nil
}

// validateStreamRetryPatterns はストリーム内エラー判定パターンを検証する。
func validateStreamRetryPatterns(name string, patterns []string) error {
	if len(patterns) > MaxStreamRetryPatterns {
		return fmt.Errorf("%s は %d 件以下で指定してください: %d", name, MaxStreamRetryPatterns, len(patterns))
	}
	for index, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("%s の %d 件目が空です", name, index+1)
		}
		if utf8.RuneCountInString(pattern) > MaxStreamRetryPatternRunes {
			return fmt.Errorf("%s の %d 件目は %d 文字以内にしてください",
				name, index+1, MaxStreamRetryPatternRunes)
		}
	}
	return nil
}

// validReasoningEffort はプリセットで指定できる Thinking Level かを返す。
// reasoning.Valid へ寄せる（セッション画面と二重実装しない）。
func validReasoningEffort(effort string) bool {
	return reasoning.Valid(effort)
}

// hasControlRune は制御文字を含むかを返す。改行・タブも制御文字に含まれる。
func hasControlRune(value string) bool {
	return strings.ContainsFunc(value, unicode.IsControl)
}

// LogConfig はログ設定。Dir が空なら stderr のみに出す。
type LogConfig struct {
	Dir string `json:"dir"`
}

// LimitsConfig は入力・添付の上限。
type LimitsConfig struct {
	AttachmentMaxBytes     int `json:"attachment_max_bytes"`
	AttachmentRequestBytes int `json:"attachment_request_bytes"`
	MessageMaxRunes        int `json:"message_max_runes"`
}

// SessionRetentionConfig はセッション保持とゴミ箱の自動処理の設定（セッション保持・ゴミ箱復元計画書 §4）。
//
// 既定値は Defaults が持ち、loadFile の json.Unmarshal が未指定キーだけを補う。
// mergeDefaults で補完しないため、明示した 0 は無効の意味として 0 のまま残る（subagent 節と同じ扱い）。
type SessionRetentionConfig struct {
	// MaxSessionsPerCWD は cwd ごとに保持する通常セッション（root・非一時）の最大件数。0 は無効（無制限）。
	MaxSessionsPerCWD int `json:"max_sessions_per_cwd"`
	// TrashRetentionDays はゴミ箱に入れてから物理削除するまでの日数。0 は無効（手動 purge のみ）。
	TrashRetentionDays int `json:"trash_retention_days"`
}

// SessionMenuConfig はヘッダーの既存セッションメニューの設定。
type SessionMenuConfig struct {
	// MaxPerCWD はメニューに出す cwd ごとの最新セッションの最大件数（1 以上）。
	MaxPerCWD int `json:"max_per_cwd"`
}

// Defaults は home を保存先とする既定設定を返す。
func Defaults(home string) Config {
	return Config{
		Server: ServerConfig{
			Addr:               "127.0.0.1:8108",
			BasePath:           "",
			AllowedHosts:       []string{"localhost", "127.0.0.1"},
			OpenBrowser:        false,
			ShutdownTimeoutSec: 10,
			MaxConcurrentRuns:  4,
		},
		UI:              UIConfig{Locale: string(i18n.LocaleJA)},
		DefaultProvider: DefaultProviderName,
		Providers:       defaultProviders(),
		DB:              DBConfig{Path: filepath.Join(home, "freeman.sqlite")},
		Agent: AgentConfig{
			AgentSessionConfig: AgentSessionConfig{
				ReasoningEffort:    "high",
				BashTimeoutSec:     120,
				ToolOutputMaxChars: 4000,
				MaxCostUSD:         0, // 0 は無効
				ProgressUpdates:    true,
				Compaction: CompactionConfig{
					Enabled:          true,
					ReserveTokens:    16384,
					KeepRecentTokens: 20000,
				},
				RequestMaxRetries:   4,
				StreamMaxRetries:    5,
				StreamIdleTimeoutMS: 300000,
			},
			MaxDurationMin: 0, // 0 は無制限
		},
		Log: LogConfig{Dir: ""},
		MCP: MCPConfig{
			TimeoutMS:       DefaultMCPTimeoutMS,
			MaxTools:        DefaultMCPMaxTools,
			MaxMessageBytes: DefaultMCPMaxMessageBytes,
			MaxCallsPerTurn: DefaultMCPMaxCallsPerTurn,
			// Freeman はサーバ起点のメッセージを解釈しないため、単独 SSE は既定で無効にする
			// （D-MCP-10）。false を明示した設定は Unmarshal が上書きする。
			DisableStandaloneSSE: true,
			CacheFile:            DefaultMCPCacheFile(home),
		},
		Tools: ToolsConfig{
			Search: ToolsSearchConfig{
				MaxResults:           DefaultToolsSearchMaxResults,
				DetailSchemaMaxChars: DefaultToolsSearchDetailSchemaMaxChars,
			},
		},
		Subagent: defaultSubagent(),
		SessionRetention: SessionRetentionConfig{
			MaxSessionsPerCWD:  DefaultSessionRetentionMaxPerCWD,
			TrashRetentionDays: DefaultTrashRetentionDays,
		},
		SessionMenu: SessionMenuConfig{
			MaxPerCWD: DefaultSessionMenuMaxPerCWD,
		},
		Limits: LimitsConfig{
			AttachmentMaxBytes:     2 << 20,
			AttachmentRequestBytes: 4 << 20,
			MessageMaxRunes:        20000,
		},
		Home: home,
	}
}

// defaultSubagent は subagent 節の既定値を返す（§4.7）。
func defaultSubagent() SubagentConfig {
	enabled := true
	return SubagentConfig{
		Enabled:         &enabled,
		MaxCostUSD:      0, // 0 は無効
		CallMaxCostUSD:  5.0,
		MaxCallsPerCall: 200,
		MaxTasks:        8,
		MaxParallel:     4,
		MaxConcurrent:   4,
		TaskMaxChars:    20000,
		MaxDurationMin:  30, // 0 は無制限
	}
}

// defaultProviders は標準プリセットを返す。
func defaultProviders() map[string]ProviderConfig {
	return map[string]ProviderConfig{
		"opencode-go": {
			Protocol:      "openai-chat",
			BaseURL:       "https://opencode.ai/inference/go/openai/v1",
			ModelsURL:     "https://opencode.ai/inference/go/v1/models",
			APIKey:        "",
			APIKeyEnv:     "OPENCODE_API_KEY",
			DefaultModel:  "",
			SessionHeader: "x-opencode-session",
			UserAgent:     DefaultUserAgent,
			RequestExtra: map[string]any{
				"stream_options": map[string]any{"include_usage": true},
			},
			TimeoutSeconds: 300,
		},
		"openrouter": {
			Protocol:      "openai-chat",
			BaseURL:       "https://openrouter.ai/api/v1",
			APIKey:        "",
			APIKeyEnv:     "OPENROUTER_API_KEY",
			DefaultModel:  "",
			SessionHeader: "x-session-id",
			UserAgent:     DefaultUserAgent,
			Headers: map[string]string{
				"HTTP-Referer": "http://localhost:8108",
				"X-Title":      "Freeman",
			},
			RequestExtra: map[string]any{
				"stream_options": map[string]any{"include_usage": true},
			},
			TimeoutSeconds: 300,
		},
		// Command Code（GOAT プランの Provider API）。公式ドキュメント:
		// https://commandcode.ai/docs/provider
		// OpenAI 互換の /chat/completions と /responses、Anthropic 互換の
		// /messages を提供する。Freeman は openai-chat で送るため、Claude 系など
		// /messages のみのモデルは対象外（モデル同期で supported_endpoints を確認すること）。
		// ZDR（Zero Data Retention）は x-cmd-zdr: 1 ヘッダーで強制される:
		// https://commandcode.ai/docs/resources/zdr
		// 固定ヘッダーとして全リクエスト（推論・モデル取得）に付与するため、
		// ZDR 非対応モデルを選ぶと 422 等で失敗し、非 ZDR 経路へは落ちない。
		"commandcode-goat": {
			Protocol:     "openai-chat",
			BaseURL:      "https://api.commandcode.ai/provider/v1",
			APIKey:       "",
			APIKeyEnv:    "CMD_API_KEY",
			DefaultModel: "",
			// 2026-12-23 から Provider API はセッション ID 必須（欠落時は
			// 400 session_id_required）。Freeman のセッション ID をこの
			// ヘッダーで送る（会話ごとに 1 つ、印刷可能 ASCII 256 文字以内）。
			SessionHeader: "CommandCode-Session-Id",
			UserAgent:     DefaultUserAgent,
			Headers: map[string]string{
				"x-cmd-zdr": "1",
			},
			TimeoutSeconds: 300,
		},
		"gemini": {
			Protocol:       "gemini",
			BaseURL:        "https://generativelanguage.googleapis.com/v1beta",
			APIKey:         "",
			APIKeyEnv:      "GEMINI_API_KEY",
			DefaultModel:   "gemini-4-helium",
			UserAgent:      DefaultUserAgent,
			TimeoutSeconds: 300,
		},
	}
}

// Home は FREEMAN_HOME を絶対パスで返す。未設定なら ~/.freeman。
// FREEMAN_HOME の "~" は展開しない。
func Home() (string, error) {
	if raw := strings.TrimSpace(os.Getenv(EnvHome)); raw != "" {
		home, err := filepath.Abs(raw)
		if err != nil {
			return "", fmt.Errorf("%s の解決に失敗しました: %s: %w", EnvHome, raw, err)
		}
		return home, nil
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("ホームディレクトリの解決に失敗しました: %w", err)
	}
	return filepath.Join(dir, DefaultHomeDirName), nil
}

// LoadOptions は Load の上書き項目。zero value なら環境変数などの既定解決を使う。
type LoadOptions struct {
	// Home は保存先ディレクトリの絶対パス。空なら FREEMAN_HOME / ~/.freeman を解決する。
	Home string
}

// Load は保存先の config.json を読み込む。存在しなければ既定設定を 0600 で生成する。
// 不正な JSON は行・列付きのエラーにし、既定値で上書きしない。
func Load(logger *slog.Logger) (*Config, error) {
	return LoadWithOptions(logger, LoadOptions{})
}

// LoadWithOptions は opts で指定した保存先の config.json を Load と同じ手順で読み込む。
func LoadWithOptions(logger *slog.Logger, opts LoadOptions) (*Config, error) {
	logger = orLogger(logger)

	home := opts.Home
	if home == "" {
		var err error
		home, err = Home()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(home, homeDirMode); err != nil {
		return nil, fmt.Errorf("%s の作成に失敗しました: %s: %w", EnvHome, home, err)
	}

	path := filepath.Join(home, ConfigFileName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		// 起動時の Load だけが既定の設定ファイルを生成する。
		// 既定のプロファイルを入れるのはこの生成時だけで、既存ファイルには補わない。
		cfg := Defaults(home)
		cfg.ConfigPath = path
		// 初回生成時のみ OS のロケール設定から判定する。Defaults() には混ぜない。
		cfg.UI.Locale = string(i18n.DetectLocale())
		if err := createDefault(path, cfg); err != nil {
			return nil, err
		}
		logger.Info("設定ファイルを生成しました", "path", path)
		return &cfg, nil
	} else if err != nil {
		return nil, fmt.Errorf("設定ファイルの確認に失敗しました: %s: %w", path, err)
	}
	return loadFile(path, home, logger)
}

// Reload は保存先の config.json を読み込む。ファイルの作成もディレクトリの作成も行わない。
//
// 画面表示のように GET で現在の設定を参照する用途で使う（Load は未存在時に既定設定を
// 生成する副作用を持つため）。未存在はエラーにする。
func Reload(logger *slog.Logger) (*Config, error) {
	return ReloadWithOptions(logger, LoadOptions{})
}

// ReloadWithOptions は opts で指定した保存先の config.json を Reload と同じ手順で読み込む。
// 起動時に --home で home を指定した場合は、環境変数ではなく起動時の値を優先する。
func ReloadWithOptions(logger *slog.Logger, opts LoadOptions) (*Config, error) {
	home := opts.Home
	if home == "" {
		var err error
		home, err = Home()
		if err != nil {
			return nil, err
		}
	}
	return loadFile(filepath.Join(home, ConfigFileName), home, orLogger(logger))
}

// ReadMCP は config.json から mcp の節だけを読む。GET の画面表示で現在の MCP 設定を
// 参照する用途を想定し、ディレクトリやファイルの作成・API キーの復号は行わない。
func ReadMCP(path string) (MCPConfig, error) {
	cfg := Defaults(filepath.Dir(path))
	data, err := os.ReadFile(path)
	if err != nil {
		return MCPConfig{}, fmt.Errorf("設定ファイルの読み込みに失敗しました: %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return MCPConfig{}, fmt.Errorf("設定ファイルの解析に失敗しました: %s: %w", path, jsonError(data, err))
	}
	// 画面は MCP の節だけを見るため、起動時と同じ既定値を補ってから返す。
	if cfg.MCP.TimeoutMS == 0 {
		cfg.MCP.TimeoutMS = DefaultMCPTimeoutMS
	}
	if cfg.MCP.MaxTools == 0 {
		cfg.MCP.MaxTools = DefaultMCPMaxTools
	}
	if cfg.MCP.MaxMessageBytes == 0 {
		cfg.MCP.MaxMessageBytes = DefaultMCPMaxMessageBytes
	}
	// mcp.max_calls_per_turn は既定が 0（無制限）で、Defaults の値をそのまま残す。
	mergeMCPServers(&cfg.MCP)
	return cfg.MCP, nil
}

// ReadTools は config.json から tools の節だけを現在の値で読む。
//
// /options の件数表示（R-TS-16）が、起動時のスナップショットではなく現在の
// config.json を基準にできるようにする。ReadMCP と同じく、ファイルの作成・
// 検証・API キーの復号は行わない。
func ReadTools(path string) (ToolsConfig, error) {
	cfg := Defaults(filepath.Dir(path))
	data, err := os.ReadFile(path)
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("設定ファイルの読み込みに失敗しました: %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ToolsConfig{}, fmt.Errorf("設定ファイルの解析に失敗しました: %s: %w", path, jsonError(data, err))
	}
	// 画面は tools の節だけを見るため、起動時と同じ既定値を補ってから返す。
	if cfg.Tools.Search.MaxResults == 0 {
		cfg.Tools.Search.MaxResults = DefaultToolsSearchMaxResults
	}
	if cfg.Tools.Search.DetailSchemaMaxChars == 0 {
		cfg.Tools.Search.DetailSchemaMaxChars = DefaultToolsSearchDetailSchemaMaxChars
	}
	return cfg.Tools, nil
}

// loadFile は path の設定を読み、既定値の補完・API キーの復号・検証を行う。
func loadFile(path, home string, logger *slog.Logger) (*Config, error) {
	cfg := Defaults(home)
	cfg.ConfigPath = path

	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("設定ファイルの確認に失敗しました: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("設定ファイルが通常ファイルではありません: %s", path)
	}
	// Windows の FileMode は読み取り専用属性しか表さず、0600 の検査は意味を持たない。
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != configFileMode {
		logger.Warn("config.json の権限が 0600 ではありません。API キーを含むため 0600 にしてください",
			"path", path, "mode", fmt.Sprintf("%04o", perm))
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("設定ファイルの読み込みに失敗しました: %s: %w", path, err)
	}
	// providers はファイルに書かれた内容だけを使う。既定のプロファイルや各項目の既定値は
	// 補わない（既定プロファイルは config.json の生成時だけ書き込む）。書かれていなければ
	// 空になり、default_provider の検証で起動エラーになる。
	cfg.Providers = nil
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("設定ファイルの解析に失敗しました: %s: %w", path, jsonError(data, err))
	}
	mergeDefaults(&cfg)
	if err := cfg.decryptAPIKeys(); err != nil {
		return nil, fmt.Errorf("設定ファイルの内容が不正です: %s: %w", path, err)
	}
	if err := cfg.normalize(); err != nil {
		return nil, fmt.Errorf("設定ファイルの内容が不正です: %s: %w", path, err)
	}
	return &cfg, nil
}

// decryptAPIKeys は providers.*.api_key と server.api_token の暗号化済みの値を復号する。
//
// 平文の値は以前の形式としてそのまま受け付ける。暗号化済みの値があるときだけ
// secret.key を読む。api_token は用途別 AAD で復号する。
func (c *Config) decryptAPIKeys() error {
	needsKey := secret.IsEncrypted(c.Server.APIToken)
	if !needsKey {
		for _, provider := range c.Providers {
			if secret.IsEncrypted(provider.APIKey) {
				needsKey = true
				break
			}
		}
	}
	if !needsKey {
		return nil
	}
	cipher, err := secret.Load(c.Home)
	if err != nil {
		return err
	}
	for name, provider := range c.Providers {
		if !secret.IsEncrypted(provider.APIKey) {
			continue
		}
		plain, err := cipher.Decrypt(provider.APIKey)
		if err != nil {
			return fmt.Errorf("providers.%s.api_key: %w", name, err)
		}
		provider.APIKey = plain
		c.Providers[name] = provider
	}
	if secret.IsEncrypted(c.Server.APIToken) {
		plain, err := cipher.DecryptWithAAD(c.Server.APIToken, secret.AADAPIToken)
		if err != nil {
			return fmt.Errorf("server.api_token: %w", err)
		}
		c.Server.APIToken = plain
	}
	return nil
}

// ValidateForUse は DB の設定を重ねたあとの検証を行う（mergeDefaults + normalize と同じ規則）。
func (c *Config) ValidateForUse() error {
	mergeDefaults(c)
	return c.normalize()
}

// ResolveAPIToken は起動時に 1 回だけ呼ぶ API トークン解決。
// 環境変数 FREEMAN_API_TOKEN があれば優先し、短い値はエラーにする（トークン自体は出さない）。
func (c *Config) ResolveAPIToken() (string, error) {
	token, _, err := c.ResolveAPITokenSource()
	return token, err
}

// ResolveAPITokenSource はトークンと由来（環境変数優先かどうか）を返す。
// 空白のみの環境変数は未設定として画面表示の設定値へ戻し、前後の空白は取り除く。
// 文字数判定は「32 文字以上」の計画に合わせ Rune 数で行う（多バイト文字をバイト数で
// 水増ししない）。既存の名前・説明の上限も Rune 数で統一している。
func (c *Config) ResolveAPITokenSource() (token string, fromEnv bool, err error) {
	token = strings.TrimSpace(c.Server.APIToken)
	if envToken := strings.TrimSpace(os.Getenv(EnvAPIToken)); envToken != "" {
		token = envToken
		fromEnv = true
	}
	if token != "" && utf8.RuneCountInString(token) < MinAPITokenLength {
		return "", fromEnv, fmt.Errorf("%s / server.api_token は %d 文字以上で指定してください", EnvAPIToken, MinAPITokenLength)
	}
	return token, fromEnv, nil
}

// Save は現在の設定を config.json へ原子的に書き込む。
//
// providers.*.api_key は secret.key で暗号化して保存し、平文を残さない。
// ファイルの権限は 0600 にする。
func (c *Config) Save() error {
	if c.Home == "" {
		return errors.New("設定の保存先が未設定です")
	}
	path := c.ConfigPath
	if path == "" {
		path = filepath.Join(c.Home, ConfigFileName)
	}

	// 暗号化する値があるときだけ鍵を読み込む（または作成する）。
	needsCipher := c.Server.APIToken != "" && !secret.IsEncrypted(c.Server.APIToken)
	if !needsCipher {
		for _, provider := range c.Providers {
			if provider.APIKey != "" && !secret.IsEncrypted(provider.APIKey) {
				needsCipher = true
				break
			}
		}
	}
	var cipher *secret.Cipher
	if needsCipher {
		var err error
		cipher, err = secret.LoadOrCreate(c.Home)
		if err != nil {
			return err
		}
	}

	copyCfg := *c
	copyCfg.Providers = make(map[string]ProviderConfig, len(c.Providers))
	for name, provider := range c.Providers {
		if cipher != nil && provider.APIKey != "" && !secret.IsEncrypted(provider.APIKey) {
			encrypted, err := cipher.Encrypt(provider.APIKey)
			if err != nil {
				return fmt.Errorf("providers.%s.api_key の暗号化に失敗しました: %w", name, err)
			}
			provider.APIKey = encrypted
		}
		copyCfg.Providers[name] = provider
	}
	if cipher != nil && copyCfg.Server.APIToken != "" && !secret.IsEncrypted(copyCfg.Server.APIToken) {
		encrypted, err := cipher.EncryptWithAAD(copyCfg.Server.APIToken, secret.AADAPIToken)
		if err != nil {
			return fmt.Errorf("server.api_token の暗号化に失敗しました: %w", err)
		}
		copyCfg.Server.APIToken = encrypted
	}

	data, err := json.MarshalIndent(copyCfg, "", "  ")
	if err != nil {
		return fmt.Errorf("設定の JSON 変換に失敗しました: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(path, data); err != nil {
		return err
	}
	c.ConfigPath = path
	return nil
}

// writeFileAtomic は dir に一時ファイルを作り、0600 で置き換える。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("設定ファイルの一時ファイルを作成できませんでした: %s: %w", dir, err)
	}
	tempPath := temp.Name()
	defer func() {
		// 置き換え後の削除は失敗するだけなので無視する。
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(configFileMode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("設定ファイルの権限を設定できませんでした: %s: %w", tempPath, err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("設定ファイルの書き込みに失敗しました: %s: %w", tempPath, err)
	}
	// rename 前に書き込みを確定し、クラッシュで空の config.json が残らないようにする。
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("設定ファイルの同期に失敗しました: %s: %w", tempPath, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("設定ファイルのクローズに失敗しました: %s: %w", tempPath, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("設定ファイルの置き換えに失敗しました: %s: %w", path, err)
	}
	return nil
}

// mergeDefaults は JSON の null / 空値で消えた既定値を戻す。
// providers は補わない。既定のプロファイルは config.json の生成時だけ書き込み、
// 既存ファイルでは書かれている内容をそのまま使う。
func mergeDefaults(cfg *Config) {
	defaults := Defaults(cfg.Home)
	if cfg.DefaultProvider == "" {
		cfg.DefaultProvider = defaults.DefaultProvider
	}
	if cfg.UI.Locale == "" {
		cfg.UI.Locale = defaults.UI.Locale
	}
	if len(cfg.Server.AllowedHosts) == 0 {
		// 空配列で Host 検証を無効化できてしまわないよう、既定値に戻す。
		cfg.Server.AllowedHosts = defaults.Server.AllowedHosts
	}
	if cfg.Server.Addr == "" {
		cfg.Server.Addr = defaults.Server.Addr
	}
	if cfg.Agent.ReasoningEffort == "" {
		cfg.Agent.ReasoningEffort = defaults.Agent.ReasoningEffort
	}
	if cfg.Agent.BashTimeoutSec == 0 {
		cfg.Agent.BashTimeoutSec = defaults.Agent.BashTimeoutSec
	}
	if cfg.Agent.ToolOutputMaxChars == 0 {
		cfg.Agent.ToolOutputMaxChars = defaults.Agent.ToolOutputMaxChars
	}
	if cfg.Agent.RequestMaxRetries == 0 {
		cfg.Agent.RequestMaxRetries = defaults.Agent.RequestMaxRetries
	}
	if cfg.Agent.StreamMaxRetries == 0 {
		cfg.Agent.StreamMaxRetries = defaults.Agent.StreamMaxRetries
	}
	if cfg.Agent.StreamIdleTimeoutMS == 0 {
		cfg.Agent.StreamIdleTimeoutMS = defaults.Agent.StreamIdleTimeoutMS
	}
	if cfg.Agent.Compaction.ReserveTokens == 0 {
		cfg.Agent.Compaction.ReserveTokens = defaults.Agent.Compaction.ReserveTokens
	}
	if cfg.Agent.Compaction.KeepRecentTokens == 0 {
		cfg.Agent.Compaction.KeepRecentTokens = defaults.Agent.Compaction.KeepRecentTokens
	}
	if cfg.Limits.AttachmentMaxBytes == 0 {
		cfg.Limits.AttachmentMaxBytes = defaults.Limits.AttachmentMaxBytes
	}
	if cfg.Limits.AttachmentRequestBytes == 0 {
		cfg.Limits.AttachmentRequestBytes = defaults.Limits.AttachmentRequestBytes
	}
	if cfg.Limits.MessageMaxRunes == 0 {
		cfg.Limits.MessageMaxRunes = defaults.Limits.MessageMaxRunes
	}
	if cfg.MCP.TimeoutMS == 0 {
		cfg.MCP.TimeoutMS = defaults.MCP.TimeoutMS
	}
	if cfg.MCP.MaxTools == 0 {
		cfg.MCP.MaxTools = defaults.MCP.MaxTools
	}
	if cfg.MCP.MaxMessageBytes == 0 {
		cfg.MCP.MaxMessageBytes = defaults.MCP.MaxMessageBytes
	}
	if cfg.MCP.CacheFile == "" {
		cfg.MCP.CacheFile = defaults.MCP.CacheFile
	}
	// mcp.max_calls_per_turn はここで補わない。既定が 0（無制限）で、未指定と無制限は
	// 同じ値になるため補う必要がない（R-MCP-17）。負値は normalize が拒否する。
	// mcp.disable_standalone_sse はここで補わない。既定値 true は Defaults が持ち、
	// 未指定なら json.Unmarshal が Defaults の true を残す。ここで true に戻すと
	// 明示した false が潰れる（D-MCP-10）。
	mergeMCPServers(&cfg.MCP)
	if cfg.Tools.Search.MaxResults == 0 {
		cfg.Tools.Search.MaxResults = defaults.Tools.Search.MaxResults
	}
	if cfg.Tools.Search.DetailSchemaMaxChars == 0 {
		cfg.Tools.Search.DetailSchemaMaxChars = defaults.Tools.Search.DetailSchemaMaxChars
	}
	// subagent 節はここで補わない。loadFile が Defaults へ直接 json.Unmarshal するので
	// 未指定キーは既定値のまま残り、明示した 0（max_duration_m・各コスト上限）は 0 のまま残る（§4.7）。
	// session_retention 節もここで補わない（subagent 節と同じ扱い）。0 は無効の意味で、
	// ここで既定値へ戻すと明示した 0 が潰れて自動化を無効化できなくなるため。
}

// mergeMCPServers は MCP サーバの既定値（prefix / enabled / call_timeout_ms）を補う。
func mergeMCPServers(mcp *MCPConfig) {
	for name, server := range mcp.Servers {
		if server.ToolPrefix == "" {
			server.ToolPrefix = name
		}
		if server.Enabled == nil {
			enabled := true
			server.Enabled = &enabled
		}
		if server.CallTimeoutMS == 0 {
			server.CallTimeoutMS = DefaultMCPCallTimeoutMS
		}
		mcp.Servers[name] = server
	}
}

// mergeStringMap は base の複製に over を重ねる。over が nil なら base をそのまま返す。
func mergeStringMap(base, over map[string]string) map[string]string {
	if base == nil && over == nil {
		return nil
	}
	merged := make(map[string]string, len(base)+len(over))
	maps.Copy(merged, base)
	maps.Copy(merged, over)
	return merged
}

// mergeAnyMap は base の複製に over を浅く重ねる。over が nil なら base をそのまま返す。
func mergeAnyMap(base, over map[string]any) map[string]any {
	if base == nil && over == nil {
		return nil
	}
	merged := make(map[string]any, len(base)+len(over))
	maps.Copy(merged, base)
	maps.Copy(merged, over)
	return merged
}

// normalize は設定値を検証し、相対パスを Home 基準で解決する。
func (c *Config) normalize() error {
	basePath, err := basepath.Normalize(c.Server.BasePath)
	if err != nil {
		return err
	}
	c.Server.BasePath = basePath

	if _, _, err := net.SplitHostPort(c.Server.Addr); err != nil {
		return fmt.Errorf("server.addr は host:port 形式で指定してください: %s", c.Server.Addr)
	}
	if c.Server.ShutdownTimeoutSec <= 0 {
		return fmt.Errorf("server.shutdown_timeout_sec は 1 以上で指定してください: %d", c.Server.ShutdownTimeoutSec)
	}
	if c.Server.MaxConcurrentRuns <= 0 {
		return fmt.Errorf("server.max_concurrent_runs は 1 以上で指定してください: %d", c.Server.MaxConcurrentRuns)
	}
	c.Server.AllowedHosts = normalizeHosts(c.Server.AllowedHosts)
	if len(c.Server.AllowedHosts) == 0 {
		// 空配列・空白のみの指定で Host 検証を無効化できてしまわないようにする。
		c.Server.AllowedHosts = Defaults(c.Home).Server.AllowedHosts
	}
	c.Server.APIToken = strings.TrimSpace(c.Server.APIToken)
	if c.Server.APIToken != "" && utf8.RuneCountInString(c.Server.APIToken) < MinAPITokenLength {
		return fmt.Errorf("server.api_token は %d 文字以上で指定してください", MinAPITokenLength)
	}

	if !i18n.Valid(c.UI.Locale) {
		return fmt.Errorf("ui.locale は \"ja\" または \"en\" で指定してください: %q", c.UI.Locale)
	}

	if _, ok := c.Providers[c.DefaultProvider]; !ok {
		return fmt.Errorf("default_provider が providers に存在しません: %s", c.DefaultProvider)
	}
	for name, provider := range c.Providers {
		if err := validateProvider(name, provider); err != nil {
			return err
		}
	}

	if c.DB.Path == "" {
		return fmt.Errorf("db.path が空です")
	}
	if !filepath.IsAbs(c.DB.Path) {
		c.DB.Path = filepath.Join(c.Home, c.DB.Path)
	}
	if c.Log.Dir != "" && !filepath.IsAbs(c.Log.Dir) {
		c.Log.Dir = filepath.Join(c.Home, c.Log.Dir)
	}

	if c.Agent.BashTimeoutSec <= 0 {
		return fmt.Errorf("agent.bash_timeout_s は 1 以上で指定してください: %d", c.Agent.BashTimeoutSec)
	}
	if c.Agent.ToolOutputMaxChars <= 0 {
		return fmt.Errorf("agent.tool_output_max_chars は 1 以上で指定してください: %d", c.Agent.ToolOutputMaxChars)
	}
	if err := shell.Validate(c.Agent.Shell); err != nil {
		return fmt.Errorf("agent.shell が不正です: %w", err)
	}
	if c.Agent.MaxDurationMin < 0 || c.Agent.MaxDurationMin > MaxDurationMinLimit {
		return fmt.Errorf("agent.max_duration_m は 0〜%d で指定してください: %d", MaxDurationMinLimit, c.Agent.MaxDurationMin)
	}
	if c.Agent.MaxCostUSD < 0 {
		return fmt.Errorf("agent.max_cost_usd は 0 以上で指定してください: %f", c.Agent.MaxCostUSD)
	}
	if c.Agent.RequestMaxRetries < 0 {
		return fmt.Errorf("agent.request_max_retries は 0 以上で指定してください: %d", c.Agent.RequestMaxRetries)
	}
	if c.Agent.StreamMaxRetries < 0 {
		return fmt.Errorf("agent.stream_max_retries は 0 以上で指定してください: %d", c.Agent.StreamMaxRetries)
	}
	if c.Agent.StreamIdleTimeoutMS <= 0 {
		return fmt.Errorf("agent.stream_idle_timeout_ms は 1 以上で指定してください: %d", c.Agent.StreamIdleTimeoutMS)
	}
	if err := validateStreamRetryPatterns("agent.stream_retryable_patterns", c.Agent.StreamRetryablePatterns); err != nil {
		return err
	}
	if err := validateStreamRetryPatterns("agent.stream_non_retryable_patterns", c.Agent.StreamNonRetryablePatterns); err != nil {
		return err
	}
	for name, value := range map[string]int{
		"limits.attachment_max_bytes":     c.Limits.AttachmentMaxBytes,
		"limits.attachment_request_bytes": c.Limits.AttachmentRequestBytes,
		"limits.message_max_runes":        c.Limits.MessageMaxRunes,
	} {
		if value <= 0 {
			return fmt.Errorf("%s は 1 以上で指定してください: %d", name, value)
		}
	}
	if err := c.MCP.normalize(c.Home); err != nil {
		return err
	}
	if err := ValidateSubagent(c.Subagent); err != nil {
		return err
	}
	// session_retention は 0 を許可する（無効化の意味）。
	if c.SessionRetention.MaxSessionsPerCWD < 0 {
		return fmt.Errorf("session_retention.max_sessions_per_cwd は 0 以上で指定してください: %d", c.SessionRetention.MaxSessionsPerCWD)
	}
	if c.SessionRetention.TrashRetentionDays < 0 {
		return fmt.Errorf("session_retention.trash_retention_days は 0 以上で指定してください: %d", c.SessionRetention.TrashRetentionDays)
	}
	if c.SessionMenu.MaxPerCWD < 1 {
		return fmt.Errorf("session_menu.max_per_cwd は 1 以上で指定してください: %d", c.SessionMenu.MaxPerCWD)
	}
	return c.Tools.normalize()
}

// toolNamePattern はツール名の形式。always_public の名前検証に使う（R-TS-12）。
var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// normalize は tools 節を検証する（R-TS-12）。未設定の既定値は mergeDefaults が補う。
// 不正値は既定値へ落とさずエラーにする。
func (t *ToolsConfig) normalize() error {
	if t.Search.MaxResults < 1 || t.Search.MaxResults > MaxToolsSearchResults {
		return fmt.Errorf("tools.search.max_results は 1〜%d で指定してください: %d",
			MaxToolsSearchResults, t.Search.MaxResults)
	}
	if t.Search.DetailSchemaMaxChars < 1 {
		return fmt.Errorf("tools.search.detail_schema_max_chars は 1 以上で指定してください: %d",
			t.Search.DetailSchemaMaxChars)
	}
	if len(t.Search.AlwaysPublic) > MaxToolsAlwaysPublic {
		return fmt.Errorf("tools.search.always_public は %d 件以下で指定してください: %d",
			MaxToolsAlwaysPublic, len(t.Search.AlwaysPublic))
	}
	seen := make(map[string]struct{}, len(t.Search.AlwaysPublic))
	for _, name := range t.Search.AlwaysPublic {
		if !toolNamePattern.MatchString(name) {
			return fmt.Errorf("tools.search.always_public の名前は英数字・_・- の 1〜64 文字で指定してください: %q", name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("tools.search.always_public が重複しています: %s", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// normalize は MCP 設定を検証し、相対パスを home 基準で解決する。
// mcp キーが無ければ何もしない（R-MCP-1）。
func (m *MCPConfig) normalize(home string) error {
	if m.TimeoutMS <= 0 {
		return fmt.Errorf("mcp.timeout_ms は 1 以上で指定してください: %d", m.TimeoutMS)
	}
	if m.MaxTools <= 0 {
		return fmt.Errorf("mcp.max_tools は 1 以上で指定してください: %d", m.MaxTools)
	}
	if m.MaxMessageBytes < MinMCPMaxMessageBytes {
		return fmt.Errorf("mcp.max_message_bytes は %d 以上で指定してください: %d", MinMCPMaxMessageBytes, m.MaxMessageBytes)
	}
	if m.MaxCallsPerTurn < 0 {
		return fmt.Errorf("mcp.max_calls_per_turn は 0（無制限）以上で指定してください: %d", m.MaxCallsPerTurn)
	}
	if m.CacheFile == "" {
		m.CacheFile = DefaultMCPCacheFile(home)
	}
	if !filepath.IsAbs(m.CacheFile) {
		m.CacheFile = filepath.Join(home, m.CacheFile)
	}
	// エラーを行儀よく 1 つに決めるため、サーバ名の昇順で検証する。
	prefixes := make(map[string]string, len(m.Servers))
	for _, name := range slices.Sorted(maps.Keys(m.Servers)) {
		if strings.TrimSpace(name) == "" {
			// 空の名前はツール名の <prefix> も空になり、§12.5 の規則を満たせない。
			return fmt.Errorf("mcp.servers のサーバ名が空です。サーバ名を指定してください")
		}
		if strings.ContainsAny(name, "/?#%") {
			// URL のパス・クエリ・フラグメントを壊す文字は /options の操作 URL に使えない。
			return fmt.Errorf("mcp.servers のサーバ名に使用できない文字が含まれます（/ ? # %%）: %s", name)
		}
		server := m.Servers[name]
		if err := validateMCPServer(name, server); err != nil {
			return err
		}
		if other, ok := prefixes[server.ToolPrefix]; ok {
			return fmt.Errorf("mcp.servers.%s.tool_prefix が mcp.servers.%s と重複しています: %s",
				name, other, server.ToolPrefix)
		}
		prefixes[server.ToolPrefix] = name
	}
	return nil
}

// validateMCPServer は transport と必須キーの整合を検証する。
func validateMCPServer(name string, server MCPServerConfig) error {
	switch server.Transport {
	case "stdio":
		if server.Command == "" {
			return fmt.Errorf("mcp.servers.%s.command が空です（transport が stdio の場合は必須です）", name)
		}
	case "http":
		if server.URL == "" {
			return fmt.Errorf("mcp.servers.%s.url が空です（transport が http の場合は必須です）", name)
		}
	case "":
		return fmt.Errorf("mcp.servers.%s.transport は \"stdio\" または \"http\" を指定してください", name)
	default:
		return fmt.Errorf("mcp.servers.%s.transport は \"stdio\" または \"http\" を指定してください: %q", name, server.Transport)
	}
	if server.CallTimeoutMS <= 0 {
		return fmt.Errorf("mcp.servers.%s.call_timeout_ms は 1 以上で指定してください: %d", name, server.CallTimeoutMS)
	}
	return nil
}

// validateProvider はプロファイルの必須項目を検証する。
func validateProvider(name string, provider ProviderConfig) error {
	// 空文字は既定の openai-chat とみなす。既定プリセットのマージで通常は補完されるが、
	// プリセット外プロファイルでは空文字が来る場合があるため受理する。
	switch provider.Protocol {
	case "", "openai-chat", "openai-responses", "gemini":
	default:
		return fmt.Errorf("providers.%s.protocol は \"openai-chat\"、\"openai-responses\"、または \"gemini\" を指定してください: %q", name, provider.Protocol)
	}
	if provider.BaseURL == "" {
		return fmt.Errorf("providers.%s.base_url が空です", name)
	}
	if provider.UserAgent == "" {
		return fmt.Errorf("providers.%s.user_agent が空です", name)
	}
	if provider.TimeoutSeconds <= 0 {
		return fmt.Errorf("providers.%s.timeout_seconds は 1 以上で指定してください: %d", name, provider.TimeoutSeconds)
	}
	return nil
}

// normalizeHosts は Host 名の前後空白を除き、空要素を落とす。
func normalizeHosts(hosts []string) []string {
	normalized := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if host = strings.TrimSpace(host); host != "" {
			normalized = append(normalized, host)
		}
	}
	return normalized
}

// createDefault は既定設定を 0600 で新規作成する。既に存在する場合は何もしない。
func createDefault(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("既定設定の生成に失敗しました: %w", err)
	}
	data = append(data, '\n')

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, configFileMode)
	if errors.Is(err, fs.ErrExist) {
		// 別プロセスが先に生成した場合は、そのファイルを読み込む。
		return nil
	}
	if err != nil {
		return fmt.Errorf("設定ファイルの生成に失敗しました: %s: %w", path, err)
	}
	if _, err := file.Write(data); err != nil {
		closeErr := file.Close()
		removeErr := os.Remove(path)
		return errors.Join(
			fmt.Errorf("設定ファイルの書き込みに失敗しました: %s: %w", path, err),
			closeErr, removeErr)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("設定ファイルのクローズに失敗しました: %s: %w", path, err)
	}
	return nil
}

// jsonError は encoding/json のエラーを「行・列」付きのエラーに変換する。
func jsonError(data []byte, err error) error {
	var offset int64
	var reason string
	if syntaxErr, ok := errors.AsType[*json.SyntaxError](err); ok {
		offset, reason = syntaxErr.Offset, syntaxErr.Error()
	} else if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		offset, reason = typeErr.Offset, typeErr.Error()
	} else {
		return err
	}
	line, column := lineColumn(data, offset)
	return fmt.Errorf("%d 行 %d 列: %s", line, column, reason)
}

// lineColumn は 1 始まりのバイトオフセットを 1 始まりの行・列（列はルーン数）に変換する。
func lineColumn(data []byte, offset int64) (int, int) {
	if offset <= 0 {
		return 1, 1
	}
	end := min(int(offset)-1, len(data))
	before := data[:end]
	line := 1 + bytes.Count(before, []byte("\n"))
	lastNewline := bytes.LastIndexByte(before, '\n')
	column := utf8.RuneCount(before[lastNewline+1:]) + 1
	return line, column
}

// orLogger は logger が nil なら slog.Default を返す。
func orLogger(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.Default()
}
