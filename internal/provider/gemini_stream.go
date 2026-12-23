package provider

import (
	"encoding/json"
	"fmt"
	"strings"

	"freeman/internal/transcript"
)

// geminiStreamParser は Gemini ネイティブ API（streamGenerateContent?alt=sse）の SSE を解析する。
//
// フレーミングは sseDecoder に委ね、ここでは GenerateContentResponse チャンクの解釈だけを行う。
// Gemini は [DONE] を送らずにストリームを閉じるため、Finish() で終端を確定する。
type geminiStreamParser struct {
	decoder *sseDecoder

	finished     bool
	finishReason string
	sawCandidate bool
	text         strings.Builder
	toolCalls    []transcript.ToolCall
	usage        *Usage

	onDelta              deltaFunc
	onUsage              usageFunc
	sanitize             func(string) string
	retryablePatterns    []string
	nonRetryablePatterns []string
}

// newGeminiStreamParser は指定したストリーム再試行パターンで geminiStreamParser を生成する。
func newGeminiStreamParser(onDelta deltaFunc, onUsage usageFunc, retryable, nonRetryable []string) *geminiStreamParser {
	parser := &geminiStreamParser{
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
func (p *geminiStreamParser) Push(chunk string) (bool, error) {
	if p.finished || chunk == "" {
		return false, nil
	}
	return p.decoder.Push(chunk)
}

// Finish はストリーム終端に残った行を確定する。
// Gemini の SSE は [DONE] を送らないため、応答チャンクまたは終了理由を受け取っていれば完了とみなす。
func (p *geminiStreamParser) Finish() error {
	if p.finished {
		return nil
	}
	if err := p.decoder.Finish(); err != nil {
		return err
	}
	if p.sawCandidate || p.finishReason != "" || p.usage != nil {
		p.finalize()
	}
	return nil
}

// IsFinished は終端を確定したかを返す。
func (p *geminiStreamParser) IsFinished() bool { return p.finished }

// FinishReason は正規化済みの終了理由を返す。
func (p *geminiStreamParser) FinishReason() string { return p.finishReason }

// Text は受信済みの本文全体を返す。
func (p *geminiStreamParser) Text() string { return p.text.String() }

// Usage は最後に受信した利用量を返す。無ければ nil。
func (p *geminiStreamParser) Usage() *Usage { return p.usage }

// ToolCalls は受信順に集約したツール呼び出しを返す。
func (p *geminiStreamParser) ToolCalls() []transcript.ToolCall {
	return append([]transcript.ToolCall(nil), p.toolCalls...)
}

// Reasoning は推論内容を返す。
// Gemini の thought テキストは送信側で再送せず、functionCall の thoughtSignature を
// 別途往復させるため、Responses と同じく常に空を返す（transcript.ReasoningFields との整合）。
func (p *geminiStreamParser) Reasoning() (string, string) {
	return "", ""
}

// handleData は 1 件の SSE data イベントを解釈する。
func (p *geminiStreamParser) handleData(data string) error {
	if data == "[DONE]" {
		p.finalize()
		return nil
	}

	payload, err := decodeObject([]byte(data))
	if err != nil {
		return newError("プロバイダのストリームに有効な JSON ではないイベントが含まれています", err)
	}

	if errObj, ok := objectField(payload, "error"); ok {
		return p.streamError(errObj)
	}

	if candidates, ok := payload["candidates"].([]any); ok && len(candidates) > 0 {
		if candidate, ok := candidates[0].(map[string]any); ok {
			p.sawCandidate = true
			if err := p.consumeCandidate(candidate); err != nil {
				return err
			}
		}
	}

	if usageMeta, ok := objectField(payload, "usageMetadata"); ok {
		if usage, ok := normalizeGeminiUsage(usageMeta); ok {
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

// consumeCandidate は candidates[0] からテキスト・推論・functionCall・finishReason を取り出す。
func (p *geminiStreamParser) consumeCandidate(candidate map[string]any) error {
	if content, ok := objectField(candidate, "content"); ok {
		if parts, ok := content["parts"].([]any); ok {
			for _, rawPart := range parts {
				part, ok := rawPart.(map[string]any)
				if !ok {
					continue
				}
				if err := p.consumePart(part); err != nil {
					return err
				}
			}
		}
	}
	if reason := stringField(candidate, "finishReason"); reason != "" {
		p.finishReason = normalizeGeminiFinishReason(reason)
	}
	return nil
}

// consumePart は 1 つの Gemini content part を処理する。
func (p *geminiStreamParser) consumePart(part map[string]any) error {
	if fc, ok := objectField(part, "functionCall"); ok {
		name := stringField(fc, "name")
		id := stringField(fc, "id")
		if id == "" {
			id = p.nextToolCallID()
		}
		argsJSON := "{}"
		if rawArgs, ok := fc["args"]; ok && rawArgs != nil {
			encoded, err := json.Marshal(rawArgs)
			if err != nil {
				return newError("Gemini の functionCall 引数を JSON へ変換できませんでした", err)
			}
			argsJSON = string(encoded)
		}
		p.toolCalls = append(p.toolCalls, transcript.ToolCall{
			ID:   id,
			Type: "function",
			Function: transcript.ToolFunction{
				Name:      name,
				Arguments: argsJSON,
			},
			ThoughtSignature: stringField(part, "thoughtSignature"),
		})
		return nil
	}

	text, _ := part["text"].(string)
	if text == "" {
		return nil
	}
	if isThought, _ := part["thought"].(bool); isThought {
		return nil
	}
	p.text.WriteString(text)
	if p.onDelta != nil {
		return p.onDelta(text)
	}
	return nil
}

// nextToolCallID は同一応答内の既存 ID と衝突しない ID を返す。
func (p *geminiStreamParser) nextToolCallID() string {
	used := make(map[string]struct{}, len(p.toolCalls))
	for _, call := range p.toolCalls {
		if call.ID != "" {
			used[call.ID] = struct{}{}
		}
	}
	for n := len(p.toolCalls) + 1; ; n++ {
		id := fmt.Sprintf("call_%d", n)
		if _, ok := used[id]; !ok {
			return id
		}
	}
}

// finalize は終端状態と finishReason を確定する。
func (p *geminiStreamParser) finalize() {
	if len(p.toolCalls) > 0 {
		// MAX_TOKENS や SAFETY などモデル都合の終端理由は保持し、通常終了だけを
		// tool_calls に置き換える（R-PRV-15）。
		if p.finishReason == "" || p.finishReason == "stop" {
			p.finishReason = "tool_calls"
		}
	} else if p.finishReason == "" {
		p.finishReason = "stop"
	}
	p.finished = true
}

// streamError はストリーム内エラーイベントを Error（一時障害なら ErrStreamRetryable）へ変換する。
func (p *geminiStreamParser) streamError(errObj map[string]any) error {
	code := ""
	if rawCode, ok := errObj["code"]; ok {
		code = fmt.Sprint(rawCode)
	}
	message := stringField(errObj, "message")
	status := stringField(errObj, "status")
	detail := message
	if detail == "" {
		detail = status
	}
	if detail == "" {
		detail = "不明なエラー"
	}
	detail = p.sanitize(detail)
	if retryableUpstream(code, detail+" "+status, p.retryablePatterns, p.nonRetryablePatterns) {
		return newError(fmt.Sprintf("ストリーム内で一時的なエラーが発生しました: %s", detail), ErrStreamRetryable)
	}
	return newError(fmt.Sprintf("プロバイダがストリーム内でエラーを返しました: %s", detail), nil)
}

// normalizeGeminiFinishReason は Gemini の finishReason を OpenAI 互換の語彙へ寄せる。
func normalizeGeminiFinishReason(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// normalizeGeminiUsage は Gemini の usageMetadata を Usage へ変換する。
// CompletionTokens には OpenAI 形式と同様に推論トークン（thoughtsTokenCount）を含める。
func normalizeGeminiUsage(raw map[string]any) (Usage, bool) {
	if len(raw) == 0 {
		return Usage{}, false
	}
	usage := Usage{}
	found := false
	if v, ok := intField(raw, "promptTokenCount"); ok {
		usage.PromptTokens, found = v, true
	}
	candidates := 0
	if v, ok := intField(raw, "candidatesTokenCount"); ok {
		candidates, found = v, true
	}
	thoughts := 0
	if v, ok := intField(raw, "thoughtsTokenCount"); ok {
		thoughts, found = v, true
		usage.ReasoningTokens = v
	}
	usage.CompletionTokens = candidates + thoughts
	if v, ok := intField(raw, "cachedContentTokenCount"); ok {
		usage.CachedTokens, found = v, true
	}
	if v, ok := intField(raw, "totalTokenCount"); ok {
		usage.TotalTokens, found = v, true
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage, found
}
