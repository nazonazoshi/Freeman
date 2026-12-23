package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// DecodeArgs はツール引数を厳密にデコードする。
//
// 未知キー・型不一致・JSON 以外の値はすべてエラーにする（R-TOL-11）。
// subagent パッケージも同じ規則で引数を検証するため export する。
func DecodeArgs(raw json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("引数がありません")
	}
	if trimmed[0] != '{' {
		return errors.New("引数は JSON オブジェクトで指定してください")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	// オブジェクトの後ろに別の JSON 値が続く入力を拒否する。
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return errors.New("引数の後に余分な JSON があります")
	}
	return nil
}

// Fail は ERROR: 接頭辞の失敗結果を返す（R-TOL-9）。
func Fail(format string, args ...any) (Outcome, error) {
	return Outcome{Text: "ERROR: " + fmt.Sprintf(format, args...), Failed: true}, nil
}
