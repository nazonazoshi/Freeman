package provider

import (
	"encoding/json"
	"maps"
	"strings"

	"freeman/internal/transcript"
)

// geminiSkipThoughtSignature は、Gemini 以外で生成された functionCall を履歴として送る際に
// thoughtSignature 検証を回避するための公式バイパス値。
const geminiSkipThoughtSignature = "skip_thought_signature_validator"

// geminiPayload は Gemini ネイティブ API（streamGenerateContent）のリクエスト本文を組み立てる。
//
// request_extra は最後に浅くマージし、プロファイル値を優先する。
// OpenAI 互換専用の stream_options / prompt_cache_key はマージ後にも削除する。
func (c *Client) geminiPayload(req Request) (map[string]any, error) {
	payload := map[string]any{
		"contents": geminiContents(req.Messages),
	}
	if req.System != "" {
		payload["systemInstruction"] = map[string]any{
			"parts": []map[string]any{
				{"text": req.System},
			},
		}
	}
	if len(req.Tools) > 0 {
		payload["tools"] = []map[string]any{
			{"functionDeclarations": geminiFunctionDeclarations(req.Tools)},
		}
	}
	applyGeminiReasoningEffort(payload, req.ReasoningEffort)
	maps.Copy(payload, c.profile.RequestExtra)
	delete(payload, "stream_options")
	delete(payload, "prompt_cache_key")
	return payload, nil
}

// geminiContents は transcript メッセージ列を Gemini の contents 配列へ変換する。
//
// 連続する RoleTool メッセージは単一の user エントリ（複数 functionResponse パート）へまとめる。
// tool メッセージは ToolCallID のみを持つため、先行する assistant の tool_calls から関数名を引く。
func geminiContents(messages []transcript.Message) []map[string]any {
	contents := make([]map[string]any, 0, len(messages))
	toolNames := map[string]string{}
	var pendingToolParts []map[string]any

	flushToolParts := func() {
		if len(pendingToolParts) == 0 {
			return
		}
		contents = append(contents, map[string]any{
			"role":  "user",
			"parts": pendingToolParts,
		})
		pendingToolParts = nil
	}

	for _, message := range messages {
		if message.Role == transcript.RoleTool {
			name := toolNames[message.ToolCallID]
			if name == "" {
				name = message.ToolCallID
			}
			pendingToolParts = append(pendingToolParts, geminiFunctionResponsePart(message.ToolCallID, name, message.Content.Text()))
			continue
		}
		flushToolParts()

		switch message.Role {
		case transcript.RoleAssistant:
			parts := geminiModelParts(message, toolNames)
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, map[string]any{
				"role":  "model",
				"parts": parts,
			})
		default:
			parts := geminiUserParts(message)
			if len(parts) == 0 {
				parts = []map[string]any{{"text": ""}}
			}
			contents = append(contents, map[string]any{
				"role":  "user",
				"parts": parts,
			})
		}
	}
	flushToolParts()
	return contents
}

// geminiModelParts は assistant メッセージを Gemini の model parts へ変換する。
//
// functionCall に thoughtSignature が無い場合（他モデルから切り替えた履歴など）は、
// 先頭の functionCall パートに公式のバイパス値を付与して 400 を回避する。
func geminiModelParts(message transcript.Message, toolNames map[string]string) []map[string]any {
	parts := make([]map[string]any, 0, 1+len(message.ToolCalls))
	if text := message.Content.Text(); text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	for index, call := range message.ToolCalls {
		if call.ID != "" && call.Function.Name != "" {
			toolNames[call.ID] = call.Function.Name
		}
		fc := map[string]any{
			"name": call.Function.Name,
			"args": geminiToolArgs(call.Function.Arguments),
		}
		if call.ID != "" {
			fc["id"] = call.ID
		}
		part := map[string]any{"functionCall": fc}
		if call.ThoughtSignature != "" {
			part["thoughtSignature"] = call.ThoughtSignature
		} else if index == 0 {
			part["thoughtSignature"] = geminiSkipThoughtSignature
		}
		parts = append(parts, part)
	}
	return parts
}

// geminiUserParts は user メッセージを Gemini の user parts へ変換する。
// 画像は data URL を inlineData へ変換する。
func geminiUserParts(message transcript.Message) []map[string]any {
	rawParts := message.Content.Parts()
	if rawParts == nil {
		return []map[string]any{{"text": message.Content.Text()}}
	}
	parts := make([]map[string]any, 0, len(rawParts))
	for _, part := range rawParts {
		switch part.Type {
		case "text":
			parts = append(parts, map[string]any{"text": part.Text})
		case "image_url":
			if part.ImageURL == nil {
				continue
			}
			if mimeType, data, ok := parseDataURL(part.ImageURL.URL); ok {
				parts = append(parts, map[string]any{
					"inlineData": map[string]any{
						"mimeType": mimeType,
						"data":     data,
					},
				})
			}
		default:
			if part.Text != "" {
				parts = append(parts, map[string]any{"text": part.Text})
			}
		}
	}
	return parts
}

// geminiFunctionResponsePart はツール実行結果を functionResponse パートへ変換する。
// Gemini の response は JSON オブジェクト必須のため、オブジェクト以外の文字列は output キーで包む。
func geminiFunctionResponsePart(callID, name, rawOutput string) map[string]any {
	var respObj map[string]any
	if err := json.Unmarshal([]byte(rawOutput), &respObj); err != nil || respObj == nil {
		respObj = map[string]any{"output": rawOutput}
	}
	fr := map[string]any{
		"name":     name,
		"response": respObj,
	}
	if callID != "" {
		fr["id"] = callID
	}
	return map[string]any{"functionResponse": fr}
}

// geminiFunctionDeclarations は provider.Tool 列を Gemini の functionDeclarations へ変換する。
// 標準 JSON Schema をそのまま渡すため parametersJsonSchema を使用する。
func geminiFunctionDeclarations(tools []Tool) []map[string]any {
	decls := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		decl := map[string]any{
			"name":        tool.Function.Name,
			"description": tool.Function.Description,
		}
		if len(tool.Function.Parameters) > 0 {
			decl["parametersJsonSchema"] = tool.Function.Parameters
		}
		decls = append(decls, decl)
	}
	return decls
}

// geminiToolArgs は JSON 文字列のツール引数をオブジェクトへ変換する。
// 解釈できない場合や空の場合は空オブジェクトを返す。
func geminiToolArgs(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(trimmed), &args); err != nil || args == nil {
		return map[string]any{}
	}
	return args
}

// applyGeminiReasoningEffort は Thinking Level を generationConfig.thinkingConfig へ変換する。
// 空・auto・off・none は送らずモデル既定に任せる。
func applyGeminiReasoningEffort(payload map[string]any, effort string) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "", "auto", "off", "none":
		return
	case "minimal", "low", "medium", "high":
		genConfig, ok := payload["generationConfig"].(map[string]any)
		if !ok || genConfig == nil {
			genConfig = map[string]any{}
			payload["generationConfig"] = genConfig
		}
		genConfig["thinkingConfig"] = map[string]any{
			"thinkingLevel":   effort,
			"includeThoughts": true,
		}
	}
}

// parseDataURL は data:<mimeType>;base64,<data> を分解する。
func parseDataURL(raw string) (mimeType, data string, ok bool) {
	rest, found := strings.CutPrefix(raw, "data:")
	if !found {
		return "", "", false
	}
	meta, payload, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	mimePart, isBase64 := strings.CutSuffix(meta, ";base64")
	if !isBase64 || strings.TrimSpace(mimePart) == "" || payload == "" {
		return "", "", false
	}
	return strings.TrimSpace(mimePart), payload, true
}
