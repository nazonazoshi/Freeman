// Package transcript は transcript.json の型・検証・原子的保存を担う。
//
// transcript.json は Chat Completions の messages 配列そのもので、モデル入力の正。
// SQLite への投影は session パッケージが行い、このパッケージは DB に依存しない。
package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ロール。
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// 添付参照の URL スキーム。
const AttachmentScheme = "attachment://"

// InjectPrefix は実行中に差し込まれた利用者メッセージの接頭辞。
//
// 差し込みは同一ターンの追記であり、ターン境界に数えない（R-STS-3 / R-AGT-9）。
// UI はこの接頭辞を落として通常のユーザー発言として表示する。
const InjectPrefix = "[user]"

// HandoffSummaryPrefix は前セッションからの引き継ぎ要約ノートの接頭辞。
// ノートとしてモデルへ渡しつつ、UI では専用の要約カードとして表示する。
const HandoffSummaryPrefix = "[harness] 前セッションからの引き継ぎ要約:\n"

// IsHandoffSummary は前セッションからの引き継ぎ要約ノートかを返す。
func IsHandoffSummary(message Message) bool {
	if message.Role != RoleUser {
		return false
	}
	return strings.HasPrefix(message.Content.Text(), HandoffSummaryPrefix)
}

// Message は transcript の 1 項目（Chat Completions の message）。
type Message struct {
	Role       string     `json:"role"`
	Content    Content    `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Reasoning はモデルが返した推論内容。role=assistant のみ入る。
	// 送信時は同じプロバイダ・モデルへのリクエストにだけ付ける（R-PRV-7 の例外）。
	Reasoning *Reasoning `json:"reasoning_replay,omitempty"`
	// DurationMS はツール実行の所要時間（ミリ秒）。role=tool のみ入る。
	DurationMS *int64 `json:"duration_ms,omitempty"`
	// StartedAt はツール実行の開始時刻。role=tool のみ入る。
	StartedAt *time.Time `json:"started_at,omitempty"`
	// EndedAt はツール実行の終了時刻。role=tool のみ入る。
	EndedAt *time.Time `json:"ended_at,omitempty"`
}

// Reasoning は再送用の推論内容。
//
// 推論内容を返したプロバイダ・モデルを一緒に保持し、送信時は同じプロバイダ・モデルへの
// リクエストにだけ付ける（別モデルの推論内容は送らない）。
type Reasoning struct {
	// Text は推論内容の全文。空にはしない。
	Text string `json:"text"`
	// Field は受信したフィールド名（reasoning_content / reasoning / reasoning_text）。
	// 送信時も同じフィールド名で返す。
	Field string `json:"field"`
	// Provider / Model は推論内容を返したプロバイダ名とモデル ID。
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// ReasoningFields は推論内容を表すフィールド名。受信時はこの順で優先する（pi と同じ）。
var ReasoningFields = []string{"reasoning_content", "reasoning", "reasoning_text"}

// ToolCall は assistant のツール呼び出し。
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
	// ThoughtSignature は Gemini ネイティブ API 等が functionCall パートに付与する署名。
	// 再送が必要なプロトコルでのみ使用する（Chat / Responses へは送らない）。
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// ToolFunction はツール名と JSON 文字列の引数。
type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Part は content の 1 要素。text または image_url。
type Part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL は画像参照。URL は data URL か attachment://<id>。
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// Content は文字列または content part 配列を表す。
//
// JSON ではプレーンテキストを文字列、画像を含む場合を配列として保存する。
type Content struct {
	text  string
	parts []Part
}

// TextContent は文字列 content を返す。
func TextContent(text string) Content {
	return Content{text: text}
}

// PartsContent は content part 配列を返す。
func PartsContent(parts ...Part) Content {
	return Content{parts: parts}
}

// Text は本文テキストを返す。part 配列なら text part を連結する。
func (c Content) Text() string {
	if c.parts == nil {
		return c.text
	}
	var builder strings.Builder
	for _, part := range c.parts {
		if part.Type == "text" {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

// Parts は content part 配列の複製を返す。文字列 content なら nil。
func (c Content) Parts() []Part {
	if c.parts == nil {
		return nil
	}
	return append([]Part(nil), c.parts...)
}

// IsParts は content part 配列かを返す。
func (c Content) IsParts() bool { return c.parts != nil }

// Empty は本文も part も無いかを返す。
func (c Content) Empty() bool { return c.Text() == "" && len(c.parts) == 0 }

// MarshalJSON は文字列 content を JSON 文字列、part 配列を JSON 配列にする。
func (c Content) MarshalJSON() ([]byte, error) {
	if c.parts != nil {
		return json.Marshal(c.parts)
	}
	return json.Marshal(c.text)
}

// UnmarshalJSON は JSON 文字列または content part 配列を受け付ける。
func (c *Content) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("content が空です")
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return fmt.Errorf("content の文字列を解析できません: %w", err)
		}
		c.text = text
		c.parts = nil
		return nil
	case '[':
		var parts []Part
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return fmt.Errorf("content part 配列を解析できません: %w", err)
		}
		if parts == nil {
			parts = []Part{}
		}
		c.parts = parts
		c.text = ""
		return nil
	default:
		return fmt.Errorf("content は文字列または配列で指定してください")
	}
}

// IsInjected は実行中に差し込まれた利用者メッセージ（[user] で始まる）かを返す。
func IsInjected(message Message) bool {
	if message.Role != RoleUser {
		return false
	}
	return strings.HasPrefix(message.Content.Text(), InjectPrefix)
}

// IsNote は user ロールのハーネスノートか、実行中の差し込みメッセージかを返す。
// これらはターン境界に数えず、UI の会話本文にも出さない（R-SES-3 / R-AGT-9）。
func IsNote(message Message) bool {
	if message.Role != RoleUser {
		return false
	}
	text := message.Content.Text()
	if strings.HasPrefix(text, "[harness]") || strings.HasPrefix(text, InjectPrefix) {
		return true
	}
	rest, ok := strings.CutPrefix(text, "[turn ")
	if !ok {
		return false
	}
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	return digits > 0 && digits < len(rest) && rest[digits] == ']'
}

// AttachmentIDs は画像 part の attachment://<id> を出現順に返す。
func AttachmentIDs(message Message) []string {
	parts := message.Content.Parts()
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type != "image_url" || part.ImageURL == nil {
			continue
		}
		if id, ok := strings.CutPrefix(part.ImageURL.URL, AttachmentScheme); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
