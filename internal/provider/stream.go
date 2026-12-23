package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"freeman/internal/transcript"
)

// SSE パーサの上限。
const (
	// maxSSEEventBytes は 1 イベント（data 行の合計と未確定バッファ）の上限。
	maxSSEEventBytes = 8 << 20
	// maxToolCallsPerResponse は 1 応答に含められるツール呼び出し数の上限（暴走時の防御）。
	// Chat は parallel_tool_calls=false のため通常は 1 件だが、上流が無視して並列に返す
	// 場合もあり（8 件超の実応答でターンがエラーになった）、Responses も含めて 32 件まで受け付ける。
	maxToolCallsPerResponse = 32
	// maxToolArgumentBytes は 1 呼び出しの arguments の上限。
	maxToolArgumentBytes = 1 << 20
	// maxReasoningBytes は 1 応答の推論内容の上限（暴走時の防御）。
	// 超えたら途中で切った推論内容を送るより、従来どおり送らない方が安全なので破棄する。
	maxReasoningBytes = 8 << 20
)

// deltaFunc は本文差分の通知先。エラーを返すとストリームを中断する。
type deltaFunc func(string) error

// usageFunc は利用量の通知先。エラーを返すとストリームを中断する。
type usageFunc func(Usage) error

// sseParser は Chat Completions の Server-Sent Events を解析する。
//
// フレーミングは sseDecoder に委ね、ここでは data イベントの JSON 解釈だけを行う。
// delta.content / delta.tool_calls / finish_reason / usage を蓄積し、本文差分と
// 利用量だけを逐次通知する。ツール呼び出しは index 単位で連結して確定させる。
// delta.reasoning_content などの推論内容は onDelta へ流さず、再送用に別途蓄積する。
type sseParser struct {
	decoder *sseDecoder

	finished      bool
	finishReason  string
	text          strings.Builder
	toolCalls     map[int]*toolCallState
	toolCallOrder []int
	usage         *Usage
	reasoning     strings.Builder
	// reasoningField は最初に受信した推論内容のフィールド名。
	// 同じ内容を複数フィールドで返すプロバイダがあるため、最初のフィールドに固定する。
	reasoningField string
	// reasoningOver は上限超過で推論内容を破棄したことを表す。
	reasoningOver bool
	// onReasoningOverflow は上限超過を通知するコールバック（1 回だけ呼ぶ）。
	onReasoningOverflow func()

	onDelta              deltaFunc
	onUsage              usageFunc
	sanitize             func(string) string
	retryablePatterns    []string
	nonRetryablePatterns []string
}

// toolCallState は集約中の 1 件のツール呼び出し。
type toolCallState struct {
	ID        string
	Name      string
	Arguments strings.Builder
}

// newSSEParser は既定のストリーム再試行パターンで sseParser を生成する。
func newSSEParser(onDelta deltaFunc, onUsage usageFunc) *sseParser {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)
	return newSSEParserWithPatterns(onDelta, onUsage, retryable, nonRetryable)
}

// newSSEParserWithPatterns は指定したストリーム再試行パターンで sseParser を生成する。
func newSSEParserWithPatterns(onDelta deltaFunc, onUsage usageFunc, retryable, nonRetryable []string) *sseParser {
	parser := &sseParser{
		toolCalls:            map[int]*toolCallState{},
		onDelta:              onDelta,
		onUsage:              onUsage,
		sanitize:             func(value string) string { return value },
		retryablePatterns:    retryable,
		nonRetryablePatterns: nonRetryable,
	}
	parser.decoder = newSSEDecoder(parser.handleData)
	return parser
}

// Push はストリームの一部を解析し、データ行を 1 つ以上処理したかを返す。
// SSE のコメント行はデータに数えない（R-PRV-4）。
func (p *sseParser) Push(chunk string) (bool, error) {
	if p.finished || chunk == "" {
		return false, nil
	}
	return p.decoder.Push(chunk)
}

// Finish はストリーム終端に残った行を確定する。
func (p *sseParser) Finish() error {
	if p.finished {
		return nil
	}
	return p.decoder.Finish()
}

// IsFinished は [DONE] を受信したかを返す。
func (p *sseParser) IsFinished() bool { return p.finished }

// FinishReason は最後に受信した終了理由を返す。
func (p *sseParser) FinishReason() string { return p.finishReason }

// Text は受信済みの本文全体を返す。
func (p *sseParser) Text() string { return p.text.String() }

// Usage は最後に受信した利用量を返す。無ければ nil。
func (p *sseParser) Usage() *Usage { return p.usage }

// Reasoning は蓄積した推論内容とフィールド名を返す。無ければ空文字。
// 上限超過で破棄した場合や、空白だけの場合は返さない。
func (p *sseParser) Reasoning() (string, string) {
	if p.reasoningOver || strings.TrimSpace(p.reasoning.String()) == "" {
		return "", ""
	}
	return p.reasoning.String(), p.reasoningField
}

// ToolCalls は集約したツール呼び出しを index 順で返す。
func (p *sseParser) ToolCalls() []transcript.ToolCall {
	calls := make([]transcript.ToolCall, 0, len(p.toolCallOrder))
	for _, index := range p.toolCallOrder {
		state := p.toolCalls[index]
		calls = append(calls, transcript.ToolCall{
			ID:   state.ID,
			Type: "function",
			Function: transcript.ToolFunction{
				Name:      state.Name,
				Arguments: state.Arguments.String(),
			},
		})
	}
	return calls
}

// handleData は sseDecoder から 1 イベントを受け取り、Chat Completions 形式を解釈する。
func (p *sseParser) handleData(data string) error {
	if data == "[DONE]" {
		p.finished = true
		p.decoder.Stop()
		return nil
	}

	event, err := decodeObject([]byte(data))
	if err != nil {
		return newError("プロバイダのストリームに有効な JSON ではないイベントが含まれています", err)
	}
	if upstream, ok := objectField(event, "error"); ok {
		return p.upstreamError(upstream)
	}
	if msg, ok := event["error"].(string); ok && msg != "" {
		return p.upstreamError(map[string]any{"message": msg})
	}

	var firstChoice map[string]any
	if choices, ok := event["choices"].([]any); ok && len(choices) > 0 {
		firstChoice, _ = choices[0].(map[string]any)
	}
	if firstChoice != nil {
		if delta, ok := objectField(firstChoice, "delta"); ok {
			if err := p.consumeDelta(delta); err != nil {
				return err
			}
		}
		if reason, ok := firstChoice["finish_reason"].(string); ok && reason != "" {
			p.finishReason = reason
		}
	}

	if raw, ok := objectField(event, "usage"); ok {
		if usage, ok := NormalizeUsage(raw); ok {
			p.usage = &usage
			if p.onUsage != nil {
				if err := p.onUsage(usage); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// consumeDelta は choices[0].delta の本文とツール呼び出しを取り込む。
func (p *sseParser) consumeDelta(delta map[string]any) error {
	switch content := delta["content"].(type) {
	case string:
		if content != "" {
			p.text.WriteString(content)
			if p.onDelta != nil {
				if err := p.onDelta(content); err != nil {
					return err
				}
			}
		}
	case []any:
		text := textFromParts(content)
		if text != "" {
			p.text.WriteString(text)
			if p.onDelta != nil {
				if err := p.onDelta(text); err != nil {
					return err
				}
			}
		}
	}
	// 推論内容は本文や onDelta に混ぜず、再送用に別途蓄積する。
	p.consumeReasoning(delta)
	if calls, ok := delta["tool_calls"].([]any); ok {
		return p.collectToolCalls(calls)
	}
	return nil
}

// consumeReasoning は delta の推論内容フィールドを取り込む。
//
// ReasoningFields の順に探し、同じ内容を複数フィールドで返すプロバイダがあるため
// 最初に受信したフィールドに固定する（他のフィールドは無視する）。
// 文字列以外の値は無視してエラーにしない。上限を超えたら蓄積を破棄し、以降も取り込まない。
func (p *sseParser) consumeReasoning(delta map[string]any) {
	for _, field := range transcript.ReasoningFields {
		text, ok := delta[field].(string)
		if !ok || text == "" {
			continue
		}
		if p.reasoningField == "" {
			p.reasoningField = field
		}
		if field != p.reasoningField || p.reasoningOver {
			continue
		}
		if p.reasoning.Len()+len(text) > maxReasoningBytes {
			p.reasoningOver = true
			p.reasoning.Reset()
			if p.onReasoningOverflow != nil {
				p.onReasoningOverflow()
				p.onReasoningOverflow = nil
			}
			continue
		}
		p.reasoning.WriteString(text)
	}
}

// collectToolCalls は delta.tool_calls を index 単位で集約する。
// ストリームでは id・name が最初の断片にだけ入り、arguments は断片に分割されて届く。
func (p *sseParser) collectToolCalls(calls []any) error {
	for _, call := range calls {
		entry, ok := call.(map[string]any)
		if !ok {
			// モデル応答の構造不正として再試行対象にする。
			return newError("モデルが解釈できないツール呼び出しを返しました", ErrStreamRetryable)
		}
		// index を返さないプロバイダもあるため、その場合は直前の呼び出しへ連結する。
		index, ok := intField(entry, "index")
		if !ok {
			if len(p.toolCallOrder) == 0 {
				index = 0
			} else {
				index = p.toolCallOrder[len(p.toolCallOrder)-1]
			}
		}
		state, exists := p.toolCalls[index]
		if !exists {
			if len(p.toolCallOrder) >= maxToolCallsPerResponse {
				return newError("モデルが要求したツール呼び出しが多すぎます", nil)
			}
			state = &toolCallState{}
			p.toolCalls[index] = state
			p.toolCallOrder = append(p.toolCallOrder, index)
		}
		if id, ok := entry["id"].(string); ok && id != "" {
			state.ID = id
		}
		if function, ok := objectField(entry, "function"); ok {
			if name, ok := function["name"].(string); ok && name != "" {
				state.Name = name
			}
			if fragment, ok := function["arguments"].(string); ok && fragment != "" {
				state.Arguments.WriteString(fragment)
				if state.Arguments.Len() > maxToolArgumentBytes {
					return newError("ツール呼び出しの引数が大きすぎます", nil)
				}
			}
		}
	}
	return nil
}

// upstreamError はストリームに含まれる API エラーイベントを Error へ変換する。
func (p *sseParser) upstreamError(upstream map[string]any) error {
	rawMessage, _ := upstream["message"].(string)
	rawCode := errorCodeString(upstream["code"])
	message := ""
	if rawMessage != "" {
		message = p.sanitize(rawMessage)
	}
	code := ""
	if rawCode != "" {
		code = p.sanitize(rawCode)
	}
	detail := "プロバイダがストリーム内でエラーを返しました"
	if message != "" {
		detail += ": " + message
	}
	if code != "" {
		detail += "（code: " + code + "）"
	}
	if isContextOverflow(0, rawCode, rawMessage) {
		return newError(detail, ErrContextOverflow)
	}
	err := newError(detail, nil)
	if retryableUpstream(rawCode, rawMessage, p.retryablePatterns, p.nonRetryablePatterns) {
		return fmt.Errorf("%w: %w", ErrStreamRetryable, err)
	}
	return err
}

// textFromParts は content-parts 配列からテキスト部分を連結する。
func textFromParts(parts []any) string {
	var builder strings.Builder
	for _, part := range parts {
		typed, ok := part.(map[string]any)
		if !ok || typed["type"] != "text" {
			continue
		}
		if text, ok := typed["text"].(string); ok {
			builder.WriteString(text)
		}
	}
	return builder.String()
}

// encodeJSON は HTML エスケープなしの JSON 文字列を返す。
func encodeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, fmt.Errorf("JSON の変換に失敗しました: %w", err)
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
