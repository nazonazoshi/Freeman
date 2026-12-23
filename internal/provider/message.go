package provider

import (
	"strings"

	"freeman/internal/transcript"
)

// cacheControlType は Anthropic 系のプロンプトキャッシュ種別。
const cacheControlType = "ephemeral"

// cacheControl は content part へ付けるキャッシュのブレークポイント。
type cacheControl struct {
	Type string `json:"type"`
}

// wireMessage は Chat Completions へ送る 1 メッセージ。
//
// ReasoningContent / Reasoning / ReasoningText は推論内容の再送用。
// 同じプロバイダ・モデルが返した推論内容だけを、受信時と同じフィールド名で付ける。
type wireMessage struct {
	Role             string                `json:"role"`
	Content          any                   `json:"content"`
	ToolCalls        []transcript.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string                `json:"tool_call_id,omitempty"`
	ReasoningContent string                `json:"reasoning_content,omitempty"`
	Reasoning        string                `json:"reasoning,omitempty"`
	ReasoningText    string                `json:"reasoning_text,omitempty"`
}

// replayTarget は推論内容を付ける送信先。
type replayTarget struct {
	Provider string
	Model    string
}

// wirePart は content part。cache_control は Anthropic 系のキャッシュ指示。
type wirePart struct {
	Type         string               `json:"type"`
	Text         string               `json:"text,omitempty"`
	ImageURL     *transcript.ImageURL `json:"image_url,omitempty"`
	CacheControl *cacheControl        `json:"cache_control,omitempty"`
}

// buildMessages は system プロンプトと transcript のメッセージを Chat Completions の形式へ変換する。
//
// system が空でなければ messages の先頭に 1 件だけ差し込む（transcript には含めない）。
// cacheControl が true のとき、先頭と末尾の 1 箇所ずつに cache_control を付ける（R-CCH-3）。
// system があるときの先頭は system メッセージとする。
// target と同じプロバイダ・モデルが返した assistant メッセージには、推論内容を同じフィールド名で
// 付ける（R-PRV-7 の例外）。それ以外のプロバイダ固有の付帯フィールドは送らない。
func buildMessages(system string, messages []transcript.Message, cacheControl bool, target replayTarget) []wireMessage {
	first, last := -1, -1
	if cacheControl {
		first, last = cacheBreakpoints(messages)
	}
	wire := make([]wireMessage, 0, len(messages)+1)
	if system != "" {
		wire = append(wire, wireMessage{Role: "system", Content: systemText(system, cacheControl)})
		// 先頭のブレークポイントは system へ移す。
		first = -1
	}
	for index, message := range messages {
		wire = append(wire, buildMessage(message, index == first || index == last, target))
	}
	return wire
}

// systemText は system メッセージの content を返す。withCache のときは part 配列にする。
func systemText(system string, withCache bool) any {
	if !withCache {
		return system
	}
	return []wirePart{{Type: "text", Text: system, CacheControl: &cacheControl{Type: cacheControlType}}}
}

// cacheBreakpoints は cache_control を付ける先頭と末尾のメッセージ位置を返す。
// content が空のメッセージ（tool_calls だけの assistant）は対象にしない。対象が無ければ -1。
func cacheBreakpoints(messages []transcript.Message) (int, int) {
	first, last := -1, -1
	for index, message := range messages {
		if message.Content.Empty() {
			continue
		}
		if first < 0 {
			first = index
		}
		last = index
	}
	return first, last
}

// buildMessage は 1 メッセージを変換する。withCache のとき末尾の part に cache_control を付ける。
// target と同じプロバイダ・モデルの assistant メッセージには推論内容を付ける。
func buildMessage(message transcript.Message, withCache bool, target replayTarget) wireMessage {
	wire := wireMessage{
		Role:       message.Role,
		ToolCallID: message.ToolCallID,
	}
	if len(message.ToolCalls) > 0 {
		wire.ToolCalls = make([]transcript.ToolCall, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			if call.Type == "" {
				call.Type = "function"
			}
			// Chat Completions へは Gemini 固有の thought_signature を送らない。
			call.ThoughtSignature = ""
			wire.ToolCalls = append(wire.ToolCalls, call)
		}
	}

	if parts := message.Content.Parts(); parts != nil {
		converted := make([]wirePart, 0, len(parts))
		for index, part := range parts {
			convertedPart := wirePart{Type: part.Type, Text: part.Text}
			if part.ImageURL != nil {
				imageURL := *part.ImageURL
				convertedPart.ImageURL = &imageURL
			}
			if withCache && index == len(parts)-1 {
				convertedPart.CacheControl = &cacheControl{Type: cacheControlType}
			}
			converted = append(converted, convertedPart)
		}
		wire.Content = converted
		applyReasoning(&wire, message, target)
		return wire
	}

	text := message.Content.Text()
	if text == "" && len(wire.ToolCalls) > 0 {
		// tool_calls だけの assistant は content を送らない（null）。
		wire.Content = nil
		applyReasoning(&wire, message, target)
		return wire
	}
	if withCache {
		wire.Content = []wirePart{{
			Type:         "text",
			Text:         text,
			CacheControl: &cacheControl{Type: cacheControlType},
		}}
		applyReasoning(&wire, message, target)
		return wire
	}
	wire.Content = text
	applyReasoning(&wire, message, target)
	return wire
}

// applyReasoning は同じプロバイダ・モデルが返した推論内容を、受信時と同じフィールド名で付ける。
//
// 別モデルが出した推論内容や空の推論内容は送らない（必須モデルでも別モデル由来は
// 流用せず、従来どおりの挙動にする）。
func applyReasoning(wire *wireMessage, message transcript.Message, target replayTarget) {
	reasoning := message.Reasoning
	if message.Role != transcript.RoleAssistant || reasoning == nil || strings.TrimSpace(reasoning.Text) == "" {
		return
	}
	if reasoning.Provider != target.Provider || reasoning.Model != target.Model {
		return
	}
	switch reasoning.Field {
	case "reasoning_content":
		wire.ReasoningContent = reasoning.Text
	case "reasoning":
		wire.Reasoning = reasoning.Text
	case "reasoning_text":
		wire.ReasoningText = reasoning.Text
	}
}
