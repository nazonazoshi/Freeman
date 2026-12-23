package config_test

import (
	"testing"

	"freeman/internal/config"
)

// FuzzParseSnapshot は ParseSnapshot が任意の文字列で panic せず、
// 成功した場合は MarshalSnapshot と往復できることを固定する（R5）。
func FuzzParseSnapshot(f *testing.F) {
	f.Add(`{"default_provider":"openrouter","providers":{}}`)
	f.Add(``)
	f.Add(`not json`)
	f.Fuzz(func(t *testing.T, data string) {
		snapshot, err := config.ParseSnapshot(data)
		if err != nil {
			return
		}
		if snapshot == nil {
			return
		}
		encoded, err := config.MarshalSnapshot(snapshot)
		if err != nil {
			t.Fatalf("MarshalSnapshot が失敗しました: %v\n入力: %q", err, data)
		}
		if _, err := config.ParseSnapshot(encoded); err != nil {
			t.Fatalf("往復後の ParseSnapshot が失敗しました: %v\n入力: %q\n符号化: %q", err, data, encoded)
		}
	})
}
