package provider

import "freeman/internal/transcript"

// streamParser はプロトコル別の SSE ハンドラが満たす共通インターフェース。
type streamParser interface {
	Push(chunk string) (bool, error)
	Finish() error
	IsFinished() bool
	FinishReason() string
	Text() string
	Usage() *Usage
	ToolCalls() []transcript.ToolCall
	// Reasoning は蓄積した推論内容と受信したフィールド名を返す。無ければ空文字。
	Reasoning() (string, string)
}
