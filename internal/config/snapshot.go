package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Snapshot はセッション開始時の設定写し。sessions.config_snapshot へ JSON で保存する。
//
// API キーは保存しない。再開時の認証はユーザーの config.json から解決する（R-CFG-3）。
type Snapshot struct {
	DefaultProvider string                    `json:"default_provider"`
	Providers       map[string]ProviderConfig `json:"providers"`
	Agent           AgentSessionConfig        `json:"agent"`
	ModelOverrides  map[string]ModelOverride  `json:"model_overrides,omitempty"`
	Limits          LimitsConfig              `json:"limits"`
	// Tools はセッション開始時の tools 節。config_snapshot が NULL の既存行では無い（R-TS-11）。
	Tools ToolsConfig `json:"tools"`
	// Subagent はセッション開始時の subagent 節（R-SUB-22）。既存セッションの config.json には
	// 無いため、nil なら現在の設定を使う。
	Subagent *SubagentSessionConfig `json:"subagent,omitempty"`
}

// isZero は tools 節が未保存（ゼロ値）かを返す。
// 既存セッションの config.json には tools 節が無いため、その場合は現在の設定を使う（A-TS-15）。
func (t ToolsConfig) isZero() bool {
	return t.Search.MaxResults == 0 && t.Search.DetailSchemaMaxChars == 0 &&
		len(t.Search.AlwaysPublic) == 0 && len(t.Search.Pinned) == 0 && !t.Search.PinnedResolved
}

// Snapshot はセッションに保存する設定写しを返す。
// providers の api_key は空にし、headers / request_extra は複製する。
func (c *Config) Snapshot() Snapshot {
	providers := make(map[string]ProviderConfig, len(c.Providers))
	for name, provider := range c.Providers {
		provider.APIKey = ""
		provider.Headers = mergeStringMap(nil, provider.Headers)
		provider.RequestExtra = mergeAnyMap(nil, provider.RequestExtra)
		providers[name] = provider
	}
	overrides := make(map[string]ModelOverride, len(c.ModelOverrides))
	maps.Copy(overrides, c.ModelOverrides)
	if len(overrides) == 0 {
		overrides = nil
	}
	return Snapshot{
		DefaultProvider: c.DefaultProvider,
		Providers:       providers,
		Agent:           cloneAgentSession(c.Agent.AgentSessionConfig),
		ModelOverrides:  overrides,
		Limits:          c.Limits,
		Tools:           cloneTools(c.Tools),
		Subagent:        cloneSubagent(c.Subagent.SubagentSessionConfig),
	}
}

// cloneAgentSession は agent スナップショット設定のスライスを深く複製する。
// nil と非 nil の空スライス（[]string{}）を区別するため slices.Clone を使う。
func cloneAgentSession(cfg AgentSessionConfig) AgentSessionConfig {
	cloned := cfg
	cloned.StreamRetryablePatterns = slices.Clone(cfg.StreamRetryablePatterns)
	cloned.StreamNonRetryablePatterns = slices.Clone(cfg.StreamNonRetryablePatterns)
	return cloned
}

// cloneSubagent は subagent 節を深く複製する。
//
// 子用に Enabled = false を書き換えても親の設定を変えないよう、Enabled ポインタと
// Presets の要素まで複製する（§5 M1-1）。
func cloneSubagent(cfg SubagentSessionConfig) *SubagentSessionConfig {
	cloned := cfg
	if cfg.Enabled != nil {
		enabled := *cfg.Enabled
		cloned.Enabled = &enabled
	}
	cloned.Presets = append([]SubagentPreset(nil), cfg.Presets...)
	return &cloned
}

// cloneTools は tools 節を深く複製する。
func cloneTools(tools ToolsConfig) ToolsConfig {
	cloned := tools
	cloned.Search.AlwaysPublic = append([]string(nil), tools.Search.AlwaysPublic...)
	if len(tools.Search.Pinned) > 0 {
		cloned.Search.Pinned = make([]PinnedTool, len(tools.Search.Pinned))
		for index, item := range tools.Search.Pinned {
			item.Parameters = append(json.RawMessage(nil), item.Parameters...)
			cloned.Search.Pinned[index] = item
		}
	}
	return cloned
}

// ForSession はセッション開始時の設定を優先した実行用の設定を返す（R-CFG-2 / R-CCH-4）。
//
// providers・agent・model_overrides・limits・tools はスナップショットの値を使い、API キーと
// debug_log だけは現在のユーザー設定から補う（R-CFG-3）。debug_log は診断用でキャッシュに
// 関わらないため、現在の設定を優先する。キャッシュに関わる設定（base_url・session_header・
// user_agent・headers・request_extra）は途中のユーザー設定変更では変わらない。
// tools がゼロ値の既存行では現在の設定を使う（A-TS-15）。
// なお、プロバイダクライアントは profile.DebugLog を生成時に読むため、debug_log の変更が
// 反映されるのは次のターンや次のモデル呼び出しでクライアントを作り直してからになる。
func (c *Config) ForSession(snapshot *Snapshot) *Config {
	if snapshot == nil {
		return c
	}
	effective := *c
	providers := make(map[string]ProviderConfig, len(snapshot.Providers))
	for name, provider := range snapshot.Providers {
		if live, ok := c.Providers[name]; ok {
			provider.APIKey = live.APIKey
			// debug_log は診断用でキャッシュに関わらないため、現在の設定を優先する。
			provider.DebugLog = live.DebugLog
		}
		provider.Headers = mergeStringMap(nil, provider.Headers)
		provider.RequestExtra = mergeAnyMap(nil, provider.RequestExtra)
		providers[name] = provider
	}
	effective.DefaultProvider = snapshot.DefaultProvider
	effective.Providers = providers
	effective.Agent.AgentSessionConfig = cloneAgentSession(snapshot.Agent)
	if effective.Agent.ReasoningEffort == "" {
		effective.Agent.ReasoningEffort = c.Agent.ReasoningEffort
	}
	effective.Limits = snapshot.Limits
	if !snapshot.Tools.isZero() {
		effective.Tools = cloneTools(snapshot.Tools)
	}
	// subagent 節はスナップショットの値で固定する（R-SUB-22）。config_snapshot が
	// NULL の既存行では無いため、その場合は現在の設定を使う。
	// MaxDurationMin はスナップショット外のため live 値 c.Subagent.MaxDurationMin を保持する。
	subagent := c.Subagent.SubagentSessionConfig
	if snapshot.Subagent != nil {
		subagent = *snapshot.Subagent
	}
	effective.Subagent.SubagentSessionConfig = *cloneSubagent(subagent)
	overrides := make(map[string]ModelOverride, len(snapshot.ModelOverrides))
	maps.Copy(overrides, snapshot.ModelOverrides)
	if len(overrides) == 0 {
		overrides = nil
	}
	effective.ModelOverrides = overrides
	return &effective
}

// MarshalSnapshot はスナップショットを DB 保存用の JSON 文字列にする。
// 保存層で保証するため、全 provider の API キーを空にしてから Marshal する。
func MarshalSnapshot(snapshot *Snapshot) (string, error) {
	if snapshot == nil {
		return "", nil
	}
	cleaned := snapshot.Clone()
	for name, provider := range cleaned.Providers {
		provider.APIKey = ""
		cleaned.Providers[name] = provider
	}
	data, err := json.Marshal(cleaned)
	if err != nil {
		return "", fmt.Errorf("セッション設定の変換に失敗しました: %w", err)
	}
	return string(data), nil
}

// ParseSnapshot は DB に保存された JSON 文字列をスナップショットに戻す。
// 空文字はスナップショット無しとして nil を返す。
func ParseSnapshot(data string) (*Snapshot, error) {
	if data == "" {
		return nil, nil
	}
	var snapshot Snapshot
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		return nil, fmt.Errorf("セッション設定の解析に失敗しました: %w", err)
	}
	return &snapshot, nil
}

// Clone はスナップショットの深い複製を返す。nil のときは nil。
func (s *Snapshot) Clone() *Snapshot {
	if s == nil {
		return nil
	}
	cloned := *s
	if s.Providers != nil {
		cloned.Providers = make(map[string]ProviderConfig, len(s.Providers))
	}
	for name, provider := range s.Providers {
		provider.Headers = mergeStringMap(nil, provider.Headers)
		provider.RequestExtra = mergeAnyMap(nil, provider.RequestExtra)
		cloned.Providers[name] = provider
	}
	if s.ModelOverrides != nil {
		cloned.ModelOverrides = make(map[string]ModelOverride, len(s.ModelOverrides))
		maps.Copy(cloned.ModelOverrides, s.ModelOverrides)
	}
	cloned.Agent = cloneAgentSession(s.Agent)
	cloned.Tools = cloneTools(s.Tools)
	cloned.Subagent = cloneSubagentPtr(s.Subagent)
	return &cloned
}

// cloneSubagentPtr は subagent 節へのポインタの深い複製を返す。
func cloneSubagentPtr(cfg *SubagentSessionConfig) *SubagentSessionConfig {
	if cfg == nil {
		return nil
	}
	cloned := cloneSubagent(*cfg)
	return cloned
}
