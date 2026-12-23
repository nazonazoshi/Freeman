// Package sse は Server-Sent Events の書き込みを担う。
//
// イベントは `event: <name>\ndata: <payload>\n\n` の形式で出力し、1 イベントごとに
// flush する。JSON は HTML エスケープなしで符号化する。
package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ContentType は SSE の Content-Type。
const ContentType = "text/event-stream"

// Writer は 1 本の SSE レスポンスへイベントを書き込む。
type Writer struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	fail error
}

// NewWriter は Writer を生成し、SSE 用のヘッダーを設定する。
func NewWriter(w http.ResponseWriter) *Writer {
	header := w.Header()
	header.Set("Content-Type", ContentType)
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no")
	return &Writer{w: w, rc: http.NewResponseController(w)}
}

// Failed は最初に発生した書き込みエラーを返す。書き込み後は以後の出力を捨てる。
func (w *Writer) Failed() error { return w.fail }

// Event は JSON に変換したデータをイベントとして送る。
func (w *Writer) Event(name string, data any) error {
	return w.EventWithID("", name, data)
}

// EventWithID は id 行付きでイベントを送る（§4.7）。id が空なら id 行を出さない。
func (w *Writer) EventWithID(id, name string, data any) error {
	payload, err := marshal(data)
	if err != nil {
		return err
	}
	frame := "event: " + name + "\ndata: " + payload + "\n\n"
	if id != "" {
		frame = "id: " + id + "\n" + frame
	}
	return w.write(frame)
}

// Comment は接続維持用のコメント行を送る。
func (w *Writer) Comment(text string) error {
	return w.write(": " + text + "\n\n")
}

// write は本文を書き込んで flush する。最初のエラー以降は出力しない。
func (w *Writer) write(body string) error {
	if w.fail != nil {
		return w.fail
	}
	if _, err := w.w.Write([]byte(body)); err != nil {
		w.fail = fmt.Errorf("SSE の書き込みに失敗しました: %w", err)
		return w.fail
	}
	// 期限設定に対応しない Writer（テスト用の記録器など）は ErrNotSupported を返すため、
	// 接続断と同じ扱いにせず書き込みを続ける。
	if err := w.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.fail = fmt.Errorf("SSE のフラッシュに失敗しました: %w", err)
		return w.fail
	}
	return nil
}

// marshal は HTML エスケープと末尾改行を除いた JSON 文字列を返す。
func marshal(data any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return "", fmt.Errorf("SSE データの JSON 変換に失敗しました: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
