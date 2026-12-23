package sse_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"freeman/internal/web/sse"
)

// TestEventWritesSSEFrame は Event が event / data 行と空行を書き、flush することを固定する。
func TestEventWritesSSEFrame(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := sse.NewWriter(recorder)

	if err := writer.Event("delta", map[string]string{"text": "<b>&"}); err != nil {
		t.Fatalf("Event が失敗しました: %v", err)
	}
	if got, want := recorder.Body.String(), "event: delta\ndata: {\"text\":\"<b>&\"}\n\n"; got != want {
		t.Fatalf("本文 = %q, want %q", got, want)
	}
	// JSON は HTML エスケープしない（HTML 断片をそのまま差し込むため）。
	if strings.Contains(recorder.Body.String(), `\u003c`) {
		t.Fatalf("JSON が HTML エスケープされています: %q", recorder.Body.String())
	}
	if recorder.Flushed != true {
		t.Fatal("書き込み後に flush していません")
	}
}

// TestNewWriterSetsHeaders は SSE 用のヘッダーを固定する。
func TestNewWriterSetsHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	sse.NewWriter(recorder)

	header := recorder.Header()
	if got := header.Get("Content-Type"); got != sse.ContentType {
		t.Fatalf("Content-Type = %q, want %q", got, sse.ContentType)
	}
	for _, key := range []string{"Cache-Control", "Connection", "X-Accel-Buffering"} {
		if header.Get(key) == "" {
			t.Fatalf("%s ヘッダーがありません", key)
		}
	}
}

// TestCommentWritesCommentLine は Comment が SSE のコメント行を書くことを固定する。
func TestCommentWritesCommentLine(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := sse.NewWriter(recorder)

	if err := writer.Comment("heartbeat"); err != nil {
		t.Fatalf("Comment が失敗しました: %v", err)
	}
	if got, want := recorder.Body.String(), ": heartbeat\n\n"; got != want {
		t.Fatalf("本文 = %q, want %q", got, want)
	}
}

// failingWriter は書き込みが必ず失敗する http.ResponseWriter。
type failingWriter struct {
	header http.Header
}

func (w *failingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (*failingWriter) Write([]byte) (int, error) { return 0, errors.New("書き込みできません") }

func (w *failingWriter) WriteHeader(int) {}

// TestFailedKeepsFirstErrorAndStopsWriting は最初の書き込みエラーを保持し、
// 以後の出力を捨てることを固定する。
func TestFailedKeepsFirstErrorAndStopsWriting(t *testing.T) {
	target := &failingWriter{}
	writer := sse.NewWriter(target)

	err := writer.Event("delta", map[string]string{"text": "x"})
	if err == nil {
		t.Fatal("書き込み失敗が返りませんでした")
	}
	if !strings.Contains(err.Error(), "SSE の書き込みに失敗しました") {
		t.Fatalf("エラー = %v", err)
	}
	if !errors.Is(writer.Failed(), err) {
		t.Fatalf("Failed = %v, want %v", writer.Failed(), err)
	}
	// 2 回目以降は同じエラーを返し、書き込みを試みない。
	if second := writer.Comment("x"); second != err {
		t.Fatalf("2 回目のエラー = %v, want %v", second, err)
	}
}

// TestEventReturnsMarshalError は JSON にできないデータでエラーになることを固定する。
func TestEventReturnsMarshalError(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := sse.NewWriter(recorder)

	if err := writer.Event("delta", func() {}); err == nil {
		t.Fatal("JSON 変換の失敗が返りませんでした")
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("変換に失敗したデータを書き込んでいます: %q", recorder.Body.String())
	}
	if writer.Failed() != nil {
		t.Fatalf("Failed = %v, want nil（書き込み前のエラーは記録しない）", writer.Failed())
	}
}

// TestEventWithID は id 行付きの出力と、空 id で省略されることを固定する。
func TestEventWithID(t *testing.T) {
	recorder := httptest.NewRecorder()
	writer := sse.NewWriter(recorder)
	if err := writer.EventWithID("42", "delta", map[string]string{"text": "x"}); err != nil {
		t.Fatalf("EventWithID が失敗しました: %v", err)
	}
	if want := "id: 42\nevent: delta\ndata: {\"text\":\"x\"}\n\n"; recorder.Body.String() != want {
		t.Fatalf("本文 = %q, want %q", recorder.Body.String(), want)
	}
	recorder = httptest.NewRecorder()
	writer = sse.NewWriter(recorder)
	if err := writer.EventWithID("", "delta", map[string]string{"text": "x"}); err != nil {
		t.Fatalf("EventWithID が失敗しました: %v", err)
	}
	if strings.Contains(recorder.Body.String(), "id: ") {
		t.Fatalf("空 id で id 行が出ています: %q", recorder.Body.String())
	}
}
