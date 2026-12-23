// Package provider は OpenAI 互換 Chat Completions のクライアントを提供する。
//
// プロファイル（config.json の providers）ごとに 1 クライアントを作り、HTTP・SSE 解析・
// 利用量の正規化・リトライを担う。DB には依存しない。起動時に外部ネットワークへは
// アクセスせず、モデル一覧の取得は明示操作（SyncModels）だけで行う（§4.5 / R-WEB-15）。
package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/transcript"
)

// プロファイルとリトライの既定値。
const (
	// defaultRequestMaxRetries は HTTP 429/5xx・接続失敗の再試行上限（R-PRV-3）。
	defaultRequestMaxRetries = 4
	// defaultStreamMaxRetries はストリーム中断の再試行上限（R-PRV-3）。
	defaultStreamMaxRetries = 5
	// defaultIdleTimeout はストリーム無データのタイムアウト（R-PRV-4）。
	defaultIdleTimeout = 300 * time.Second
	// defaultRetryBaseDelay は指数バックオフの初期待ち時間。
	defaultRetryBaseDelay = 500 * time.Millisecond
	// defaultRetryMaxDelay は指数バックオフの上限。
	defaultRetryMaxDelay = 30 * time.Second
	// defaultRequestTimeout はモデル一覧取得のタイムアウト。
	defaultRequestTimeout = 300 * time.Second
)

// Request は 1 回の Chat Completions リクエスト。
type Request struct {
	// Model はモデル ID。
	Model string
	// System は system プロンプト。transcript には含めず、messages の先頭へ 1 件だけ差し込む
	// （§4.2.3 / R-PRM-1）。空なら system メッセージを送らない。
	System string
	// Messages は transcript のメッセージ。プロバイダ固有の付帯フィールドは送らない。
	Messages []transcript.Message
	// Tools はツール定義。空なら tools を送らない。
	Tools []Tool
	// ReasoningEffort は Thinking Level（off / minimal / low / medium / high）。
	// 空または off なら推論強度を送らない。
	ReasoningEffort string
}

// Tool は Chat Completions のツール定義。
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction はツール名・説明・JSON Schema の引数定義。
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// EventKind はストリームイベントの種類。
type EventKind string

// ストリームイベントの種類。
const (
	// EventSnapshot は購読側の表示を Text で置き換える合図。
	// ストリームを先頭から再試行したときに送り、それまでの delta を破棄させる（R-PRV-3）。
	EventSnapshot EventKind = "snapshot"
	// EventDelta はアシスタント本文の差分。
	EventDelta EventKind = "delta"
	// EventUsage はチャンクで受信した利用量。最終値は EventDone の Usage。
	EventUsage EventKind = "usage"
	// EventDone は正常終端。Text は最終的な本文全体。
	EventDone EventKind = "done"
	// EventError は異常終端。このイベントの後にチャネルが閉じる。
	EventError EventKind = "error"
)

// Event はストリームの 1 イベント。
type Event struct {
	Kind EventKind
	// Text は EventDelta の差分、EventSnapshot の再基準化後の本文、EventDone の全文。
	Text string
	// Usage は EventUsage / EventDone の利用量。
	Usage *Usage
	// ToolCalls は EventDone で確定したツール呼び出し。
	ToolCalls []transcript.ToolCall
	// Reasoning は EventDone で確定した推論内容。無ければ空文字。
	Reasoning string
	// ReasoningField は推論内容を受信したフィールド名（reasoning_content など）。
	ReasoningField string
	// FinishReason は EventDone の終了理由。
	FinishReason string
	// Err は EventError の原因。
	Err error
}

// Options はクライアントの実行時設定。
type Options struct {
	// SessionID は session_header に載せるセッション ID。
	SessionID string
	// HTTPClient は差し替え用。nil ならタイムアウト無しの http.Client を使う
	// （ストリームは IdleTimeout で監視する）。
	HTTPClient *http.Client
	// Logger は再試行などの警告出力先。nil なら slog.Default。
	Logger *slog.Logger
	// DebugWriter は debug_log の出力先。nil なら os.Stderr。
	DebugWriter io.Writer
	// Retry はリトライ方針。nil なら既定値（§4.10 の agent.* 既定値）。
	Retry *RetryPolicy
	// ModelProtocols はモデル ID → プロトコル名のスナップショット。
	// モデルに protocol があればプロファイルの protocol より優先して解決する（§4.3）。
	// nil なら解決しない（プロファイル既定のみ）。
	ModelProtocols map[string]string
}

// RetryPolicy はリトライの上限と待ち時間。
type RetryPolicy struct {
	// RequestMaxRetries は HTTP 429/5xx・接続失敗の再試行回数。
	RequestMaxRetries int
	// StreamMaxRetries はストリーム中断の再試行回数。
	StreamMaxRetries int
	// IdleTimeout はストリーム無データのタイムアウト。
	IdleTimeout time.Duration
	// BaseDelay は指数バックオフの初期待ち時間。
	BaseDelay time.Duration
	// MaxDelay は指数バックオフの上限。Retry-After もこの値で頭打ちにする。
	MaxDelay time.Duration
	// StreamRetryablePatterns はストリーム内エラーを再試行可能と判定する文言
	// （部分一致・小文字比較）。空なら既定値を使い、指定時は既定値を置き換える。
	StreamRetryablePatterns []string
	// StreamNonRetryablePatterns は再試行しない確定的な文言。再試行パターンより優先する。
	// 指定時は既定の除外パターンへ追記される。
	StreamNonRetryablePatterns []string
}

// defaultRetryPolicy は §4.10 の既定値を返す。
func defaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		RequestMaxRetries: defaultRequestMaxRetries,
		StreamMaxRetries:  defaultStreamMaxRetries,
		IdleTimeout:       defaultIdleTimeout,
		BaseDelay:         defaultRetryBaseDelay,
		MaxDelay:          defaultRetryMaxDelay,
	}
}

// Client は 1 プロファイル分の OpenAI 互換クライアント。
type Client struct {
	name     string
	profile  config.ProviderConfig
	protocol string
	// modelProtocols はモデル ID → プロトコル名のスナップショット（生成時にコピーする）。
	modelProtocols map[string]string
	baseURL        string
	apiKey         string
	sessionID      string
	userAgent      string
	http           *http.Client
	logger         *slog.Logger
	retry          RetryPolicy
	// streamRetryable / streamNonRetryable は生成時に解決した判定パターンのスナップショット。
	streamRetryable    []string
	streamNonRetryable []string
	timeout            time.Duration
	debugLog           bool
	debug              io.Writer
}

// NewClient はプロファイルからクライアントを作る。ネットワークへはアクセスしない。
//
// API キーは providers.<name>.api_key → api_key_env の環境変数 → 空（ローカル互換
// サーバ向け）の順で解決する（R-PRV-2）。
func NewClient(name string, profile config.ProviderConfig, opts Options) (*Client, error) {
	if err := validateProtocol(name, profile.Protocol); err != nil {
		return nil, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(profile.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("providers.%s.base_url が空です", name)
	}
	if err := validateURL(baseURL); err != nil {
		return nil, fmt.Errorf("providers.%s.base_url が URL として不正です: %w", name, err)
	}
	modelsURL := strings.TrimSpace(profile.ModelsURL)
	if modelsURL != "" {
		if err := validateURL(modelsURL); err != nil {
			return nil, fmt.Errorf("providers.%s.models_url が URL として不正です: %w", name, err)
		}
	}

	retry := defaultRetryPolicy()
	if opts.Retry != nil {
		retry = *opts.Retry
		if retry.RequestMaxRetries < 0 {
			return nil, fmt.Errorf("providers.%s の request_max_retries は 0 以上で指定してください", name)
		}
		if retry.StreamMaxRetries < 0 {
			return nil, fmt.Errorf("providers.%s の stream_max_retries は 0 以上で指定してください", name)
		}
		if retry.IdleTimeout <= 0 {
			retry.IdleTimeout = defaultIdleTimeout
		}
		if retry.BaseDelay <= 0 {
			retry.BaseDelay = defaultRetryBaseDelay
		}
		if retry.MaxDelay <= 0 {
			retry.MaxDelay = defaultRetryMaxDelay
		}
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		// ストリームは長時間無音になるため、クライアント全体のタイムアウトは設けない。
		// 応答ヘッダ待ちだけは無データとして IdleTimeout で打ち切る（R-PRV-4）。
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = retry.IdleTimeout
		httpClient = &http.Client{Transport: transport}
	}
	debugWriter := opts.DebugWriter
	if debugWriter == nil {
		debugWriter = os.Stderr
	}
	timeout := time.Duration(profile.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	userAgent := strings.TrimSpace(profile.UserAgent)
	if userAgent == "" {
		userAgent = config.DefaultUserAgent
	}

	streamRetryable, streamNonRetryable := resolveStreamRetryPatterns(
		retry.StreamRetryablePatterns, retry.StreamNonRetryablePatterns)

	return &Client{
		name:               name,
		profile:            profile,
		protocol:           normalizeProtocol(profile.Protocol),
		modelProtocols:     copyModelProtocols(opts.ModelProtocols),
		baseURL:            baseURL,
		apiKey:             resolveAPIKey(profile),
		sessionID:          strings.TrimSpace(opts.SessionID),
		userAgent:          userAgent,
		http:               httpClient,
		logger:             logx.Or(opts.Logger),
		retry:              retry,
		streamRetryable:    streamRetryable,
		streamNonRetryable: streamNonRetryable,
		timeout:            timeout,
		debugLog:           profile.DebugLog,
		debug:              debugWriter,
	}, nil
}

// protocolFor はモデル ID に対するプロトコルを解決する。
//
// モデルに protocol があればそれを（空白除去のみ。既定には寄せない）、
// 無ければプロファイルの既定を返す（§4.3）。
func (c *Client) protocolFor(modelID string) string {
	if p := trimProtocol(c.modelProtocols[modelID]); p != "" {
		return p
	}
	return c.protocol
}

// resolveProtocol はモデル ID に対するプロトコルを解決し、対応を検証する。
// 対応外なら送信前に戻り値エラーにする（§4.3）。
func (c *Client) resolveProtocol(modelID string) (string, error) {
	protocol := c.protocolFor(modelID)
	if supportedProtocol(protocol) {
		return protocol, nil
	}
	return "", newError(fmt.Sprintf(
		"モデル %s はプロトコル %q を必要としますが、Freeman は %s / %s / %s のみ対応しています",
		modelID, protocol, protocolOpenAIChat, protocolOpenAIResponses, protocolGemini), nil)
}

// copyModelProtocols はモデル protocol 一覧のスナップショットを作る。
func copyModelProtocols(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	copied := make(map[string]string, len(src))
	maps.Copy(copied, src)
	return copied
}

// resolveAPIKey は api_key → api_key_env → 空 の順で API キーを解決する。
func resolveAPIKey(profile config.ProviderConfig) string {
	if key := strings.TrimSpace(profile.APIKey); key != "" {
		return key
	}
	if profile.APIKeyEnv != "" {
		return strings.TrimSpace(os.Getenv(profile.APIKeyEnv))
	}
	return ""
}

// validateURL は http / https の絶対 URL かを検証する。
func validateURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("http または https で指定してください: %q", raw)
	}
	if parsed.Host == "" {
		return fmt.Errorf("ホストがありません: %q", raw)
	}
	return nil
}
