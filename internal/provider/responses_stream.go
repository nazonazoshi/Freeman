package provider

import (
	"fmt"
	"strings"

	"freeman/internal/transcript"
)

// responsesParser は Responses API の SSE を解析する。
//
// フレーミングは sseDecoder に委ね、ここではイベントの解釈だけを行う。
// 終端は response.completed / response.incomplete / [DONE] 互換のいずれか。
type responsesParser struct {
	decoder *sseDecoder

	finished         bool
	finishReason     string
	text             strings.Builder
	toolCalls        map[int]*responsesToolCallState
	toolCallOrder    []int
	usage            *Usage
	incomplete       bool
	incompleteReason string

	onDelta              deltaFunc
	onUsage              usageFunc
	sanitize             func(string) string
	retryablePatterns    []string
	nonRetryablePatterns []string
}

// responsesToolCallState は output_index 単位で集約中の 1 件のツール呼び出し。
type responsesToolCallState struct {
	ID        string
	Name      string
	Arguments strings.Builder
	// itemID は output_index が無いイベント用の代替キー。
	itemID string
}

// newResponsesParser は既定のストリーム再試行パターンで responsesParser を生成する。
func newResponsesParser(onDelta deltaFunc, onUsage usageFunc) *responsesParser {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)
	return newResponsesParserWithPatterns(onDelta, onUsage, retryable, nonRetryable)
}

// newResponsesParserWithPatterns は指定したストリーム再試行パターンで responsesParser を生成する。
func newResponsesParserWithPatterns(onDelta deltaFunc, onUsage usageFunc, retryable, nonRetryable []string) *responsesParser {
	parser := &responsesParser{
		toolCalls:            map[int]*responsesToolCallState{},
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
func (p *responsesParser) Push(chunk string) (bool, error) {
	if p.finished || chunk == "" {
		return false, nil
	}
	return p.decoder.Push(chunk)
}

// Finish はストリーム終端に残った行を確定する。
func (p *responsesParser) Finish() error {
	if p.finished {
		return nil
	}
	return p.decoder.Finish()
}

// IsFinished は終端イベントを受信したかを返す。
func (p *responsesParser) IsFinished() bool { return p.finished }

// FinishReason は終了理由を返す。
func (p *responsesParser) FinishReason() string { return p.finishReason }

// Text は受信済みの本文全体を返す。
func (p *responsesParser) Text() string { return p.text.String() }

// Usage は最後に受信した利用量を返す。無ければ nil。
func (p *responsesParser) Usage() *Usage { return p.usage }

// Reasoning は推論内容を返す。Responses の reasoning 系は送信側で再送しないため常に空。
func (p *responsesParser) Reasoning() (string, string) { return "", "" }

// ToolCalls は集約したツール呼び出しを added の出現順で返す。
func (p *responsesParser) ToolCalls() []transcript.ToolCall {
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

// handleData は 1 イベントを受け取り、Responses 形式を解釈する。
func (p *responsesParser) handleData(data string) error {
	if data == "[DONE]" {
		p.finish()
		return nil
	}

	event, err := decodeObject([]byte(data))
	if err != nil {
		return newError("プロバイダのストリームに有効な JSON ではないイベントが含まれています", err)
	}

	eventType, _ := event["type"].(string)
	switch eventType {
	case "response.output_text.delta":
		if delta, ok := event["delta"].(string); ok && delta != "" {
			p.text.WriteString(delta)
			if p.onDelta != nil {
				if err := p.onDelta(delta); err != nil {
					return err
				}
			}
		}
	case "response.function_call_arguments.delta":
		return p.consumeArgumentsDelta(event)
	case "response.output_item.added":
		return p.consumeItemAdded(event)
	case "response.output_item.done":
		return p.consumeItemDone(event)
	case "response.completed":
		if err := p.consumeUsage(event); err != nil {
			return err
		}
		p.finish()
	case "response.incomplete":
		if err := p.consumeUsage(event); err != nil {
			return err
		}
		p.incomplete = true
		if response, ok := objectField(event, "response"); ok {
			if details, ok := objectField(response, "incomplete_details"); ok {
				if reason, ok := details["reason"].(string); ok {
					p.incompleteReason = reason
				}
			}
		}
		p.finish()
	case "response.failed":
		return p.failedError(event)
	case "error":
		return p.streamError(event)
	default:
		// reasoning_summary 等の reasoning 系・refusal・その他は無視する。
		return nil
	}
	return nil
}

// finish は終了理由を確定してストリームを止める。
func (p *responsesParser) finish() {
	if p.incomplete {
		switch p.incompleteReason {
		case "max_output_tokens":
			p.finishReason = "length"
		case "content_filter":
			// 安全上の停止は、終端検証で再試行可否を切り分けるため理由を残す。
			p.finishReason = "content_filter"
		default:
			p.finishReason = "stop"
		}
	} else if len(p.toolCallOrder) > 0 {
		p.finishReason = "tool_calls"
	} else {
		p.finishReason = "stop"
	}
	p.finished = true
	p.decoder.Stop()
}

// consumeUsage は response.usage を取り込み onUsage へ通知する。
func (p *responsesParser) consumeUsage(event map[string]any) error {
	response, ok := objectField(event, "response")
	if !ok {
		return nil
	}
	raw, ok := objectField(response, "usage")
	if !ok {
		return nil
	}
	usage, ok := NormalizeUsage(raw)
	if !ok {
		return nil
	}
	p.usage = &usage
	if p.onUsage != nil {
		if err := p.onUsage(usage); err != nil {
			return err
		}
	}
	return nil
}

// consumeArgumentsDelta は function_call の arguments 断片を連結する。
func (p *responsesParser) consumeArgumentsDelta(event map[string]any) error {
	delta, _ := event["delta"].(string)
	if delta == "" {
		return nil
	}
	_, state, err := p.stateForEvent(event)
	if err != nil {
		return err
	}
	state.Arguments.WriteString(delta)
	if state.Arguments.Len() > maxToolArgumentBytes {
		return newError("ツール呼び出しの引数が大きすぎます", nil)
	}
	return nil
}

// consumeItemAdded は function_call の id/call_id/name を登録する。
func (p *responsesParser) consumeItemAdded(event map[string]any) error {
	item, ok := objectField(event, "item")
	if !ok || item["type"] != "function_call" {
		return nil
	}
	_, state, err := p.stateForEvent(event)
	if err != nil {
		return err
	}
	if id, ok := item["call_id"].(string); ok && id != "" {
		state.ID = id
	}
	if name, ok := item["name"].(string); ok && name != "" {
		state.Name = name
	}
	if args, ok := item["arguments"].(string); ok && args != "" && state.Arguments.Len() == 0 {
		state.Arguments.WriteString(args)
	}
	return nil
}

// consumeItemDone は最終値で call_id/name/arguments を上書きする。
func (p *responsesParser) consumeItemDone(event map[string]any) error {
	item, ok := objectField(event, "item")
	if !ok || item["type"] != "function_call" {
		return nil
	}
	_, state, err := p.stateForEvent(event)
	if err != nil {
		return err
	}
	if id, ok := item["call_id"].(string); ok && id != "" {
		state.ID = id
	}
	if name, ok := item["name"].(string); ok && name != "" {
		state.Name = name
	}
	if args, ok := item["arguments"].(string); ok && args != "" {
		state.Arguments.Reset()
		state.Arguments.WriteString(args)
		if state.Arguments.Len() > maxToolArgumentBytes {
			return newError("ツール呼び出しの引数が大きすぎます", nil)
		}
	}
	return nil
}

// stateForEvent は output_index（無ければ item id）をキーに状態を返す。
// output_index と item id の両方をキー候補とし、どちらか一方でも一致する既存状態を優先する。
// これにより added→delta→done の順序で index の有無が混在しても 1 件に集約できる。
func (p *responsesParser) stateForEvent(event map[string]any) (int, *responsesToolCallState, error) {
	index, hasIndex := intField(event, "output_index")
	itemID := ""
	if item, exists := objectField(event, "item"); exists {
		if id, ok := item["id"].(string); ok {
			itemID = id
		}
	}
	if itemID == "" {
		if id, ok := event["item_id"].(string); ok {
			itemID = id
		}
	}
	if hasIndex {
		if state, exists := p.toolCalls[index]; exists {
			return index, state, nil
		}
	}
	if itemID != "" {
		for existingKey, existing := range p.toolCalls {
			if existing.itemID == itemID {
				if hasIndex && existingKey != index {
					delete(p.toolCalls, existingKey)
					p.toolCalls[index] = existing
					for i, ord := range p.toolCallOrder {
						if ord == existingKey {
							p.toolCallOrder[i] = index
						}
					}
					return index, existing, nil
				}
				return existingKey, existing, nil
			}
		}
	}
	if len(p.toolCallOrder) >= maxToolCallsPerResponse {
		return 0, nil, newError("モデルが要求したツール呼び出しが多すぎます", nil)
	}
	key := index
	if !hasIndex {
		key = -1 - len(p.toolCallOrder)
	}
	state := &responsesToolCallState{itemID: itemID}
	p.toolCalls[key] = state
	p.toolCallOrder = append(p.toolCallOrder, key)
	return key, state, nil
}

// failedError は response.failed をエラーにする。
func (p *responsesParser) failedError(event map[string]any) error {
	message := ""
	code := ""
	if response, ok := objectField(event, "response"); ok {
		if errObj, ok := objectField(response, "error"); ok {
			if value, ok := errObj["message"].(string); ok {
				message = value
			}
			code = errorCodeString(errObj["code"])
		}
	}
	p.finish()
	return &attemptError{err: p.errorDetail("response.failed", message, code)}
}

// streamError は error イベントをエラーにする。
func (p *responsesParser) streamError(event map[string]any) error {
	message := ""
	if value, ok := event["message"].(string); ok {
		message = value
	}
	code := errorCodeString(event["code"])
	p.finish()
	return &attemptError{err: p.errorDetail("error イベント", message, code)}
}

// errorDetail はエラー本文を sanitize して組み立てる。
func (p *responsesParser) errorDetail(label, message, code string) error {
	rawMessage, rawCode := message, code
	message = p.sanitize(message)
	code = p.sanitize(code)
	detail := "プロバイダがストリーム内でエラーを返しました（" + label + "）"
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
