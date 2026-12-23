package provider

import (
	"testing"
)

// FuzzSSEParser は SSE パーサが任意のチャンク分割・入力で panic しないことを固定する（R5）。
func FuzzSSEParser(f *testing.F) {
	f.Add("data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: [DONE]\n\n")
	f.Add("")
	f.Add(": keep-alive\n\ndata: [DONE]\n\n")
	f.Fuzz(func(t *testing.T, data string) {
		parser := newSSEParser(
			func(string) error { return nil },
			func(Usage) error { return nil },
		)
		// 1バイトずつ投入し、チャンク境界への依存と panic を検出する。
		for i := 0; i < len(data); i++ {
			_, _ = parser.Push(data[i : i+1])
		}
		_ = parser.Finish()
		_ = parser.Text()
		_ = parser.ToolCalls()
	})
}

// FuzzSSEDecoder はフレーミング層が任意の入力で panic しないことを固定する（R5）。
func FuzzSSEDecoder(f *testing.F) {
	f.Add("data: hello\n\n")
	f.Add("")
	f.Fuzz(func(t *testing.T, data string) {
		decoder := newSSEDecoder(func(string) error { return nil })
		for i := 0; i < len(data); i++ {
			_, _ = decoder.Push(data[i : i+1])
		}
		_ = decoder.Finish()
	})
}
