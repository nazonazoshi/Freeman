package provider

import (
	"fmt"
	"net/url"
	"strings"
)

// プロトコル名とエンドポイント。
const (
	// protocolOpenAIChat は Chat Completions プロトコル。
	protocolOpenAIChat = "openai-chat"
	// protocolOpenAIResponses は Responses プロトコル。
	protocolOpenAIResponses = "openai-responses"
	// protocolGemini は Gemini ネイティブ API（generateContent / streamGenerateContent）プロトコル。
	protocolGemini = "gemini"
	// chatEndpointPath は base_url に対する Chat Completions のパス。
	chatEndpointPath = "/chat/completions"
	// responsesEndpointPath は base_url に対する Responses のパス。
	responsesEndpointPath = "/responses"
)

// normalizeProtocol は空値を既定の Chat Completions へ正規化する。
// 前後空白も取り除く。
func normalizeProtocol(raw string) string {
	protocol := strings.TrimSpace(raw)
	if protocol == "" {
		return protocolOpenAIChat
	}
	return protocol
}

// validateProtocol はプロトコル値を検証する。
// 空値は Chat Completions とみなす（後方互換）。
func validateProtocol(name, raw string) error {
	protocol := normalizeProtocol(raw)
	if !supportedProtocol(protocol) {
		return fmt.Errorf("providers.%s.protocol は %q、%q、または %q を指定してください: %q",
			name, protocolOpenAIChat, protocolOpenAIResponses, protocolGemini, raw)
	}
	return nil
}

// trimProtocol は空白だけを取り除く。空値は既定に寄せない。
// モデル由来の値を比較するときに使う（空は「フォールバック」を意味するため）。
func trimProtocol(raw string) string {
	return strings.TrimSpace(raw)
}

// supportedProtocol は対応プロトコル（openai-chat / openai-responses / gemini）かを返す。
func supportedProtocol(protocol string) bool {
	switch protocol {
	case protocolOpenAIChat, protocolOpenAIResponses, protocolGemini:
		return true
	default:
		return false
	}
}

// endpointPath は正規化済みプロトコルに対する固定エンドポイントパスを返す。
// Gemini はモデル ID を含むため endpointURLFor を使用する。
func endpointPath(protocol string) string {
	switch normalizeProtocol(protocol) {
	case protocolOpenAIResponses:
		return responsesEndpointPath
	case protocolGemini:
		return "/models"
	default:
		return chatEndpointPath
	}
}

// endpointURLFor は解決済みプロトコルとモデル ID からリクエスト先 URL を組み立てる。
func endpointURLFor(baseURL, protocol, model string) string {
	switch normalizeProtocol(protocol) {
	case protocolOpenAIResponses:
		return baseURL + responsesEndpointPath
	case protocolGemini:
		return baseURL + "/models/" + url.PathEscape(strings.TrimSpace(model)) + ":streamGenerateContent?alt=sse"
	default:
		return baseURL + chatEndpointPath
	}
}

// debugLabelFor は解決済みプロトコルに対する debug_log のラベルを返す。
func debugLabelFor(protocol string) string {
	switch normalizeProtocol(protocol) {
	case protocolOpenAIResponses:
		return "responses"
	case protocolGemini:
		return "gemini.streamGenerateContent"
	default:
		return "chat.completions"
	}
}
