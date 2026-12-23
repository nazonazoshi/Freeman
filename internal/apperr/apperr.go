// Package apperr はアプリケーション層のエラー種別と HTTP ステータスの対応を表す。
//
// ハンドラはエラーを個別に整形せず、この型で包んで return する。
// ステータスコードへの変換とレスポンス整形は internal/web/handler の ErrorHandler が担う。
package apperr

import "net/http"

// Kind はエラーの種別。HTTP ステータスとの対応表を持つ。
type Kind int

// エラー種別。
const (
	// KindValidation は入力検証の失敗（422）。
	KindValidation Kind = iota + 1
	// KindNotFound は対象が存在しない（404）。
	KindNotFound
	// KindConflict は状態の衝突（409）。二重送信や実行中のターンなど。
	KindConflict
	// KindForbidden は権限・予約トークンの検証失敗（403）。
	KindForbidden
	// KindRunLimit は同時実行上限の超過（429）。
	KindRunLimit
	// KindUpstream は外部 API の失敗（502）。
	KindUpstream
)

// Status は種別に対応する HTTP ステータスを返す。
func (k Kind) Status() int {
	switch k {
	case KindValidation:
		return http.StatusUnprocessableEntity
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindForbidden:
		return http.StatusForbidden
	case KindRunLimit:
		return http.StatusTooManyRequests
	case KindUpstream:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

// Error はアプリケーション層のエラー。
// Message は利用者へそのまま返す文言、Err はログに残す内部要因。
// Key と Args は任意の翻訳キーと補間引数で、未設定なら Message をそのまま返す（段階移行）。
type Error struct {
	Kind    Kind
	Message string
	Err     error
	Key     string
	Args    map[string]any
}

// New は Error を生成する。
func New(kind Kind, message string, err error) *Error {
	return &Error{Kind: kind, Message: message, Err: err}
}

// Error は内部向けの文字列を返す。
func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

// Unwrap は内部要因を返す。
func (e *Error) Unwrap() error { return e.Err }

// StatusCode は echo.HTTPStatusCoder として種別に対応するステータスを返す。
func (e *Error) StatusCode() int { return e.Kind.Status() }
