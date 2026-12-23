package transcript_test

import (
	"testing"

	"freeman/internal/transcript"
)

// FuzzParse は transcript.Parse が任意の入力で panic せず、
// 成功した場合は検証済みのメッセージを返すことを固定する（R5）。
func FuzzParse(f *testing.F) {
	f.Add([]byte(validConversation))
	f.Add([]byte(`[]`))
	f.Add([]byte(`[{"role":"user","content":"x"}]`))
	f.Add([]byte{})
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, data []byte) {
		messages, err := transcript.Parse(data)
		if err != nil {
			return
		}
		if err := transcript.Validate(messages); err != nil {
			t.Fatalf("Parse 成功後の Validate が失敗しました: %v\n入力: %q", err, data)
		}
		// 往復でも panic しないこと。
		if _, err := transcript.Marshal(messages); err != nil {
			t.Fatalf("Marshal が失敗しました: %v\n入力: %q", err, data)
		}
	})
}
