package agent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"freeman/internal/provider"
	"freeman/internal/tool"
	"freeman/internal/trace"
	"freeman/internal/transcript"
)

// toolsModeLabel は model 行の tools_mode に書く値。ツールは常に検索方式である。
const toolsModeLabel = "search"

// imageDataURLPattern は画像の data URL。トレースには残さない（R-TRC-2）。
var imageDataURLPattern = regexp.MustCompile(`data:[a-zA-Z0-9.+-]+/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=]+`)

// redactedDataURL は画像 data URL の置換文言。
const redactedDataURL = "[image data URL removed]"

// ModelTrace はモデル呼び出し 1 回分のトレース（R-TRC-1）。
type ModelTrace struct {
	// At は呼び出し開始時刻。
	At time.Time
	// TurnID はターン ID。
	TurnID string
	// TurnSeq はセッション内のターン番号。
	TurnSeq int
	// Iteration はターン内のモデル呼び出し回数。
	Iteration int
	// Model はモデル ID。
	Model string
	// SystemChars は system プロンプトの文字数（本文は残さない）。
	SystemChars int
	// Messages は送信メッセージ数。
	Messages int
	// Tools は送信ツール数。
	Tools int
	// TextChars は受信した本文の文字数。
	TextChars int
	// ToolCalls は受信したツール呼び出し数。
	ToolCalls int
	// ImageTokens は送信した画像添付の見積りトークン数（§4.14）。
	ImageTokens int
	// Usage は受信した利用量。
	Usage *provider.Usage
	// PrefixSHA256 はキャッシュ対象プレフィックス（system + tools + 初回ユーザーメッセージ）の
	// SHA-256。通常ターンでは全呼び出しで同一になる（R-CCH-1 / A6）。
	PrefixSHA256 string
	// ToolsSHA256 は tools だけの SHA-256。MCP のツール更新でプレフィックスが変わったかを
	// 外部編集と区別するために使う（R-CCH-5）。
	ToolsSHA256 string
	// CacheBreakReason はプレフィックスが変わった理由（R-CCH-5）。空なら変化なし。
	CacheBreakReason string
	// DurationMS は所要時間（ミリ秒）。
	DurationMS int64
	// Error は失敗理由。
	Error string
}

// ToolTrace はツール実行 1 回分のトレース（R-TRC-1）。
type ToolTrace struct {
	// At は実行開始時刻。
	At time.Time
	// TurnID はターン ID。
	TurnID string
	// TurnSeq はセッション内のターン番号。
	TurnSeq int
	// Iteration はターン内のモデル呼び出し回数。
	Iteration int
	// Seq はセッション内で一意なツール呼び出し連番。
	Seq int
	// Name はツール名。
	Name string
	// Command はツール引数（画像 data URL は除去）。
	Command string
	// ExitCode は終了コード。
	ExitCode int
	// Failed は失敗かを表す。
	Failed bool
	// Truncated は結果を切り詰めたかを表す。
	Truncated bool
	// OutputChars は返した本文の文字数。
	OutputChars int
	// FullOutput は全文の保存先。
	FullOutput string
	// DurationMS は所要時間（ミリ秒）。
	DurationMS int64
	// ToolCallID はモデルの呼び出し ID。
	ToolCallID string
	// Origin はツールの提供元（§12.8）。組み込みツールはゼロ値で、行に mcp を出さない。
	Origin tool.Origin
	// Via は経由したメタツール名（"tool_invoke"）。直接呼び出しなら空（R-TS-15）。
	Via string
	// SearchHits は tool_search が返したツール名の一覧（R-TS-14）。
	SearchHits []string
}

// traceUsage はトレースに書く利用量。
type traceUsage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	Cost             float64 `json:"cost"`
	CostKnown        bool    `json:"cost_known"`
}

// traceEntry は trace.jsonl の 1 行。
type traceEntry struct {
	Type             string      `json:"type"`
	At               string      `json:"at"`
	TurnID           string      `json:"turn_id"`
	TurnSeq          int         `json:"turn_seq"`
	Iteration        int         `json:"iteration,omitempty"`
	Model            string      `json:"model,omitempty"`
	SystemChars      int         `json:"system_chars,omitempty"`
	Messages         int         `json:"messages,omitempty"`
	Tools            int         `json:"tools,omitempty"`
	ToolsMode        string      `json:"tools_mode,omitempty"`
	TextChars        int         `json:"text_chars,omitempty"`
	ToolCalls        int         `json:"tool_calls,omitempty"`
	ImageTokens      int         `json:"image_tokens,omitempty"`
	PrefixSHA256     string      `json:"prefix_sha256,omitempty"`
	ToolsSHA256      string      `json:"tools_sha256,omitempty"`
	CacheBreakReason string      `json:"cache_break_reason,omitempty"`
	Usage            *traceUsage `json:"usage,omitempty"`
	DurationMS       int64       `json:"duration_ms"`
	Error            string      `json:"error,omitempty"`
	Tool             *traceTool  `json:"tool,omitempty"`
}

// traceTool はトレースに書くツール実行の内容。
type traceTool struct {
	Name        string `json:"name"`
	Seq         int    `json:"seq"`
	CallID      string `json:"call_id,omitempty"`
	Command     string `json:"command,omitempty"`
	ExitCode    int    `json:"exit_code"`
	Failed      bool   `json:"failed"`
	Truncated   bool   `json:"truncated"`
	OutputChars int    `json:"output_chars"`
	FullOutput  string `json:"full_output,omitempty"`
	// MCP は MCP ツールの由来。組み込みツールの行には出さない（§12.8）。
	MCP *traceMCP `json:"mcp,omitempty"`
	// Via は経由したメタツール名。直接呼び出しの行には出さない（R-TS-15）。
	Via string `json:"via,omitempty"`
	// SearchHits は tool_search が返したツール名の一覧（R-TS-14）。
	SearchHits []string `json:"search_hits,omitempty"`
}

// traceMCP は MCP ツールの由来（§12.8）。
type traceMCP struct {
	Server    string `json:"server"`
	Transport string `json:"transport"`
	Tool      string `json:"tool"`
}

// Tracer は sessions/<id>/trace.jsonl へ 1 呼び出し 1 行を追記する（R-TRC-3）。
//
// API キー・認証ヘッダは受け取らない。画像 data URL は書き込み前に除去する（R-TRC-2）。
type Tracer struct {
	path string
}

// NewTracer は trace.jsonl のパスを受け取るトレーサーを作る。
func NewTracer(path string) *Tracer { return &Tracer{path: path} }

// Model はモデル呼び出しの行を追記する。
func (t *Tracer) Model(entry ModelTrace) error {
	line := traceEntry{
		Type:             trace.TypeModel,
		At:               entry.At.UTC().Format(time.RFC3339Nano),
		TurnID:           entry.TurnID,
		TurnSeq:          entry.TurnSeq,
		Iteration:        entry.Iteration,
		Model:            entry.Model,
		SystemChars:      entry.SystemChars,
		Messages:         entry.Messages,
		Tools:            entry.Tools,
		ToolsMode:        toolsModeLabel,
		TextChars:        entry.TextChars,
		ToolCalls:        entry.ToolCalls,
		ImageTokens:      entry.ImageTokens,
		PrefixSHA256:     entry.PrefixSHA256,
		ToolsSHA256:      entry.ToolsSHA256,
		CacheBreakReason: entry.CacheBreakReason,
		DurationMS:       entry.DurationMS,
		Error:            redact(entry.Error),
	}
	if entry.Usage != nil {
		line.Usage = &traceUsage{
			PromptTokens:     entry.Usage.PromptTokens,
			CompletionTokens: entry.Usage.CompletionTokens,
			CachedTokens:     entry.Usage.CachedTokens,
			CacheWriteTokens: entry.Usage.CacheWriteTokens,
			Cost:             entry.Usage.Cost,
			CostKnown:        entry.Usage.CostKnown,
		}
	}
	return t.append(line)
}

// Tool はツール実行の行を追記する。
func (t *Tracer) Tool(entry ToolTrace) error {
	line := &traceTool{
		Name:        entry.Name,
		Seq:         entry.Seq,
		CallID:      entry.ToolCallID,
		Command:     redact(entry.Command),
		ExitCode:    entry.ExitCode,
		Failed:      entry.Failed,
		Truncated:   entry.Truncated,
		OutputChars: entry.OutputChars,
		FullOutput:  entry.FullOutput,
		Via:         entry.Via,
		SearchHits:  entry.SearchHits,
	}
	if origin := entry.Origin.MCP; origin != nil {
		line.MCP = &traceMCP{Server: origin.Server, Transport: origin.Transport, Tool: origin.Tool}
	}
	return t.append(traceEntry{
		Type:       trace.TypeTool,
		At:         entry.At.UTC().Format(time.RFC3339Nano),
		TurnID:     entry.TurnID,
		TurnSeq:    entry.TurnSeq,
		Iteration:  entry.Iteration,
		DurationMS: entry.DurationMS,
		Tool:       line,
	})
}

// append は 1 行を JSON で追記する。ファイルは 0600 で作る。
func (t *Tracer) append(line traceEntry) error {
	return trace.Append(t.path, line)
}

// redact は画像 data URL を除去する（R-TRC-2）。
func redact(text string) string {
	return imageDataURLPattern.ReplaceAllString(text, redactedDataURL)
}

// traceToolTarget はツール行に記録する名前と引数を返す。
//
// tool_invoke 経由なら name は対象ツール名、command は対象ツールの引数にする（R-TS-15）。
// 引数は、オブジェクトなら compact JSON、オブジェクトを表す文字列ならその文字列、
// 省略なら {} にする。
func traceToolTarget(call transcript.ToolCall, result tool.Result) (string, string) {
	if result.Target == "" {
		return call.Function.Name, call.Function.Arguments
	}
	return result.Target, invokedCommand(call.Function.Arguments)
}

// invokedCommand は tool_invoke の call 引数から対象ツールの引数を取り出す。
func invokedCommand(arguments string) string {
	var decoded struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		return "{}"
	}
	raw := strings.TrimSpace(string(decoded.Arguments))
	switch {
	case raw == "", raw == "null":
		return "{}"
	case strings.HasPrefix(raw, `"`):
		var text string
		if err := json.Unmarshal([]byte(raw), &text); err != nil {
			return "{}"
		}
		return text
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(raw)); err != nil {
		return raw
	}
	return compact.String()
}
