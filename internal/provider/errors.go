package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 診断情報の上限。
const (
	// maxDiagnosticLength はエラー詳細に残す最大長。
	maxDiagnosticLength = 2048
	// maxErrorBodyBytes はエラー応答として読む上限。
	maxErrorBodyBytes = 64 << 10
)

// 秘密情報を伏せるパターン。
var (
	bearerPattern     = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;"]+`)
	credentialPattern = regexp.MustCompile(
		`(?i)(api[_-]?key|authorization|access[_-]?token|secret)(["']?\s*[:=]\s*["']?)[^"'\s,;}]+`)
	// dataURLPattern は画像の data URL を伏せる（R-TRC-2）。
	dataURLPattern = regexp.MustCompile(`(?i)(data:[a-z0-9.+/-]+;base64,)[a-z0-9+/=]+`)
)

// ErrContextOverflow は入力がモデルのコンテキスト上限を超過したエラーを表す。
var ErrContextOverflow = errors.New("context overflow")

// ErrStreamRetryable はストリーム内の一時的な上流エラーを表す。
// client.go はこれを見て attemptError に stageStream / retryable を立てる。
var ErrStreamRetryable = errors.New("一時的なストリームエラー")

// defaultStreamRetryablePatterns はストリーム内エラーを再試行可能と判定する既定文言。
var defaultStreamRetryablePatterns = []string{
	"overloaded",
	"temporarily unavailable",
	"try again",
	"rate limit",
	"timeout",
	"upstream",
}

// defaultStreamNonRetryablePatterns はストリーム内エラーを再試行しない既定文言。
var defaultStreamNonRetryablePatterns = []string{
	"insufficient_quota",
	"billing",
	"quota exceeded",
	"usage limit",
	"out of budget",
}

// resolveStreamRetryPatterns は設定値から実行時の再試行/除外パターンを返す。
// 再試行パターンは空なら既定値を使い、指定時は既定値を置き換える。
// 除外パターンは既定値へ追記する。比較時に毎回正規化しないよう小文字化して複製する。
func resolveStreamRetryPatterns(retryable, nonRetryable []string) (resolvedRetry, resolvedNonRetry []string) {
	if len(retryable) == 0 {
		resolvedRetry = normalizeLowerPatterns(defaultStreamRetryablePatterns)
	} else {
		resolvedRetry = normalizeLowerPatterns(retryable)
	}
	combined := make([]string, 0, len(defaultStreamNonRetryablePatterns)+len(nonRetryable))
	combined = append(combined, defaultStreamNonRetryablePatterns...)
	combined = append(combined, nonRetryable...)
	resolvedNonRetry = normalizeLowerPatterns(combined)
	return resolvedRetry, resolvedNonRetry
}

// normalizeLowerPatterns は空白を除去して小文字化した非空パターンの複製を返す。
func normalizeLowerPatterns(patterns []string) []string {
	out := make([]string, 0, len(patterns))
	for _, pat := range patterns {
		if trimmed := strings.ToLower(strings.TrimSpace(pat)); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// retryableUpstream はストリーム内エラーが再試行可能かを返す。
// 除外パターン → 数値 code（A 案）→ 再試行パターン（B 案）の順に判定する。
func retryableUpstream(code, message string, retryable, nonRetryable []string) bool {
	lower := strings.ToLower(message + " " + code)
	for _, pat := range nonRetryable {
		if strings.Contains(lower, pat) {
			return false
		}
	}
	if n, err := strconv.Atoi(strings.TrimSpace(code)); err == nil && retryableStatus(n) {
		return true
	}
	for _, pat := range retryable {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// Error はプロバイダ呼び出しの失敗。
//
// Message は秘密情報を伏せた利用者向けの文言。原因は Unwrap で辿れる。
type Error struct {
	Message string
	Err     error
}

// Error は利用者向けの文言を返す。
func (e *Error) Error() string { return e.Message }

// Unwrap は原因を返す。
func (e *Error) Unwrap() error { return e.Err }

// newError は Error を生成する。
func newError(message string, err error) *Error {
	return &Error{Message: message, Err: err}
}

// contextError は context の終了を表す Error を返す。
func contextError(ctx context.Context) *Error {
	if err := ctx.Err(); err != nil {
		return newError("リクエストは中断されました", err)
	}
	return newError("リクエストは中断されました", nil)
}

// attemptStage は試行の失敗がどの段階で起きたかを表す。
// リトライ予算を HTTP リクエスト（R-PRV-3 の request_max_retries）と
// ストリーム中断（stream_max_retries）で分けるために使う。
type attemptStage int

const (
	// stageRequest は応答ヘッダを受け取る前の失敗。
	stageRequest attemptStage = iota
	// stageStream は SSE の受信中に起きた失敗。
	stageStream
)

// attemptError は 1 回の試行の失敗。
type attemptError struct {
	stage  attemptStage
	status int
	// retryable は同じ段階の再試行で回復しうるかを表す。
	retryable bool
	// retryAfter は Retry-After から読み取った待ち時間。0 なら指数バックオフを使う。
	retryAfter time.Duration
	// stripStreamOptions は 400 の未知フィールド再送（R-PRV-5）を表す。
	stripStreamOptions bool
	err                error
}

// Error は内側のエラー文言を返す。
func (e *attemptError) Error() string { return e.err.Error() }

// Unwrap は内側のエラーを返す。
func (e *attemptError) Unwrap() error { return e.err }

// retryableStatus は再試行してよい HTTP ステータスかを返す。
func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// parseRetryAfter は Retry-After ヘッダを待ち時間へ変換する。解釈できなければ 0。
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		if wait := time.Until(at); wait > 0 {
			return wait
		}
	}
	return 0
}

// backoff は指数バックオフの待ち時間を返す。Retry-After があればそれを優先する。
func backoff(policy RetryPolicy, retry int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if retryAfter > policy.MaxDelay {
			return policy.MaxDelay
		}
		return retryAfter
	}
	if retry < 1 {
		retry = 1
	}
	if retry > 16 {
		return policy.MaxDelay
	}
	wait := policy.BaseDelay << (retry - 1)
	if wait <= 0 || wait > policy.MaxDelay {
		return policy.MaxDelay
	}
	return wait
}

// sleepContext は待ち時間だけ待つ。context が終わればそのエラーを返す。
func sleepContext(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// sanitize は API キー・認証ヘッダ・画像 data URL を伏せ、長さを制限する。
func (c *Client) sanitize(value string) string {
	value = c.maskSecrets(value)
	if len(value) > maxDiagnosticLength {
		value = strings.ToValidUTF8(value[:maxDiagnosticLength], "")
	}
	return value
}

// maskSecrets は API キー・認証ヘッダ・画像 data URL を伏せる。長さは変更しない
// （debug_log の本文など、長さ制限を別に行う用途のため）。
func (c *Client) maskSecrets(value string) string {
	if c.apiKey != "" {
		value = strings.ReplaceAll(value, c.apiKey, "[REDACTED]")
	}
	value = dataURLPattern.ReplaceAllString(value, "$1[REDACTED]")
	value = bearerPattern.ReplaceAllString(value, "Bearer [REDACTED]")
	value = credentialPattern.ReplaceAllString(value, "$1$2[REDACTED]")
	return value
}

// httpError は HTTP エラー応答を Error へ変換する。本文は伏せ字にしたうえで残す。
func (c *Client) httpError(status int, body []byte) *Error {
	detail := ""
	overflowCode := ""
	overflowMessage := ""
	if decoded, err := decodeObject(body); err == nil {
		detail = c.formatErrorDetail(decoded)
		overflowCode, overflowMessage = extractErrorCodeMessage(decoded)
	}
	if detail == "" {
		detail = c.sanitize(strings.TrimSpace(string(body)))
		if len(detail) > 300 {
			detail = strings.ToValidUTF8(detail[:300], "")
		}
	}
	if overflowMessage == "" {
		overflowMessage = string(body)
	}
	message := fmt.Sprintf("%s（HTTP %d）", messageForStatus(status), status)
	if detail != "" {
		message += ": " + detail
	}
	var cause error
	if isContextOverflow(status, overflowCode, overflowMessage) {
		cause = ErrContextOverflow
	}
	return newError(message, cause)
}

// extractErrorCodeMessage はデコード済み JSON 応答から error.code / error.message を取り出す。
// error が文字列形式、または error.code が数値形式（json.Number）の応答も扱う。
func extractErrorCodeMessage(response map[string]any) (code, message string) {
	switch body := response["error"].(type) {
	case map[string]any:
		code = errorCodeString(body["code"])
		message, _ = body["message"].(string)
	case string:
		message = body
	}
	if message == "" {
		message, _ = response["message"].(string)
	}
	return code, message
}

// errorCodeString は JSON の code 値（文字列または json.Number）を文字列へ変換する。
func errorCodeString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

// isContextOverflow は HTTP ステータス・エラーコード・本文からコンテキスト上限超過を判定する。
func isContextOverflow(status int, code, message string) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return false
	case http.StatusRequestEntityTooLarge:
		return true
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "context_length_exceeded", "model_context_window_exceeded":
		return true
	}
	lower := strings.ToLower(message)
	for _, pattern := range []string{
		"maximum context length",
		"context length exceeded",
		"context window exceeded",
		"context_length_exceeded",
		"exceeds the context window",
		"too many tokens",
		"prompt is too long",
		"maximum prompt length",
	} {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return strings.Contains(lower, "input exceeds") && strings.Contains(lower, "context")
}

// formatErrorDetail はエラー応答から調査に必要な項目だけを取り出す。
func (c *Client) formatErrorDetail(response map[string]any) string {
	details := map[string]any{}
	body, _ := response["error"].(map[string]any)
	for _, key := range []string{"message", "code", "type", "param"} {
		if value, ok := body[key].(string); ok && value != "" {
			details[key] = c.sanitize(value)
		}
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		meta := map[string]any{}
		for _, key := range []string{"provider_name", "error_code", "upstream_id"} {
			if value, ok := metadata[key].(string); ok && value != "" {
				meta[key] = c.sanitize(value)
			}
		}
		if len(meta) > 0 {
			details["metadata"] = meta
		}
	}
	if len(details) == 0 {
		if value, ok := response["message"].(string); ok && value != "" {
			details["message"] = c.sanitize(value)
		}
	}
	if len(details) == 0 {
		return ""
	}
	encoded, err := encodeJSON(details)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// messageForStatus は HTTP ステータスから利用者向けメッセージを作る。
func messageForStatus(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "API キーまたは利用権限を確認してください"
	case http.StatusPaymentRequired:
		return "利用残高または利用上限を確認してください"
	case http.StatusNotFound:
		return "指定したモデルまたはエンドポイントを利用できません"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "プロバイダの応答がタイムアウトしました"
	case http.StatusTooManyRequests:
		return "リクエストが混み合っています"
	}
	if status >= 500 {
		return "プロバイダで一時的な障害が発生しています"
	}
	return "プロバイダがリクエストを処理できませんでした"
}

// decodeObject は JSON オブジェクトを数値精度を保ってデコードする。
func decodeObject(body []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var decoded map[string]any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}
