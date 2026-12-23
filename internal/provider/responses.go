package provider

import (
	"maps"
	"strings"

	"freeman/internal/transcript"
)

// responsesInput は transcript メッセージ列を Responses の input item 列へ変換する。
//
// system が空でなければ先頭に developer メッセージを 1 件だけ置く（transcript には含めない）。
// assistant は本文の message を先に、function_call を後に並べる。
// user の空文字列も 1 item として送り、順序を保つ。
func responsesInput(system string, messages []transcript.Message) []map[string]any {
	input := make([]map[string]any, 0, len(messages)+1)
	if system != "" {
		input = append(input, map[string]any{
			"role":    "developer",
			"content": system,
		})
	}
	for _, message := range messages {
		input = append(input, responsesItemsForMessage(message)...)
	}
	return input
}

// responsesItemsForMessage は 1 メッセージを Responses の input item に変換する。
func responsesItemsForMessage(message transcript.Message) []map[string]any {
	switch message.Role {
	case transcript.RoleAssistant:
		items := make([]map[string]any, 0, 1+len(message.ToolCalls))
		if text := message.Content.Text(); text != "" {
			items = append(items, map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []map[string]any{
					{"type": "output_text", "text": text, "annotations": []any{}},
				},
				"status": "completed",
			})
		}
		for _, call := range message.ToolCalls {
			items = append(items, map[string]any{
				"type":      "function_call",
				"call_id":   call.ID,
				"name":      call.Function.Name,
				"arguments": call.Function.Arguments,
				"status":    "completed",
			})
		}
		return items
	case transcript.RoleTool:
		return []map[string]any{{
			"type":    "function_call_output",
			"call_id": message.ToolCallID,
			"output":  message.Content.Text(),
		}}
	default:
		// user（および未知ロール）は input_text / input_image の part 列へ変換する。
		// assistant の image part は送らない（同期規則で user 側へ移される）。
		parts := message.Content.Parts()
		if parts == nil {
			return []map[string]any{{
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": message.Content.Text()},
				},
			}}
		}
		content := make([]map[string]any, 0, len(parts))
		for _, part := range parts {
			switch part.Type {
			case "text":
				content = append(content, map[string]any{
					"type": "input_text",
					"text": part.Text,
				})
			case "image_url":
				detail := "auto"
				url := ""
				if part.ImageURL != nil {
					url = part.ImageURL.URL
					if part.ImageURL.Detail != "" {
						detail = part.ImageURL.Detail
					}
				}
				content = append(content, map[string]any{
					"type":      "input_image",
					"image_url": url,
					"detail":    detail,
				})
			default:
				content = append(content, map[string]any{
					"type": "input_text",
					"text": part.Text,
				})
			}
		}
		return []map[string]any{{
			"role":    "user",
			"content": content,
		}}
	}
}

// responsesTools は provider.Tool 列を Responses のフラット形式へ変換する。
func responsesTools(tools []Tool) []map[string]any {
	converted := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		item := map[string]any{
			"type":        "function",
			"name":        tool.Function.Name,
			"description": tool.Function.Description,
			"parameters":  tool.Function.Parameters,
		}
		converted = append(converted, item)
	}
	return converted
}

// applyResponsesReasoningEffort は Thinking Level を reasoning.effort へ変換する。
// 空・auto・off・none は送らない。対応しないレベルは上流の責務とする（計画書 §4.5）。
func applyResponsesReasoningEffort(payload map[string]any, effort string) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "", "auto", "off", "none":
		return
	case "minimal", "low", "medium", "high", "xhigh", "max":
		payload["reasoning"] = map[string]any{"effort": effort}
	}
}

// responsesPayload は Responses API のリクエスト本文を組み立てる。
//
// request_extra は最後に浅くマージしプロファイル値を優先する（計画書 §4.6）。
// stream_options は Responses 形式では意味を持たないため、マージ後にも削除する。
func (c *Client) responsesPayload(req Request) (map[string]any, error) {
	payload := map[string]any{
		"model":  req.Model,
		"input":  responsesInput(req.System, req.Messages),
		"stream": true,
		"store":  false,
	}
	if len(req.Tools) > 0 {
		payload["tools"] = responsesTools(req.Tools)
		payload["tool_choice"] = "auto"
	}
	applyResponsesReasoningEffort(payload, req.ReasoningEffort)
	maps.Copy(payload, c.profile.RequestExtra)
	delete(payload, "stream_options")
	// prompt_cache_key は v1 では送らない（Chat 側の R-PRV-6 と同方針）。
	delete(payload, "prompt_cache_key")
	return payload, nil
}
