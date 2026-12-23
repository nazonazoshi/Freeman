package session_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/attachment"
	"freeman/internal/transcript"
)

// pngDataURL はテスト用の PNG を data URL にする。
func pngDataURL(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// TestSyncImportsAssistantDataURLImage は assistant の data URL 画像が添付へ取り込まれ、
// transcript には attachment:// だけが残ることを確認する。
func TestSyncImportsAssistantDataURLImage(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	dataURL := pngDataURL(t)

	if _, err := s.Append(t.Context(), "", transcript.Message{
		Role: transcript.RoleAssistant,
		Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "確認画像です。"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: dataURL, Detail: "auto"}},
		),
	}); err != nil {
		t.Fatalf("同期に失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	if len(messages) != 1 {
		t.Fatalf("メッセージ数 = %d, want 1", len(messages))
	}
	parts := messages[0].Content.Parts()
	if len(parts) != 2 {
		t.Fatalf("content part 数 = %d, want 2: %+v", len(parts), parts)
	}
	url := parts[1].ImageURL.URL
	if !strings.HasPrefix(url, transcript.AttachmentScheme) {
		t.Fatalf("画像が attachment:// になっていません: %s", url)
	}
	id := strings.TrimPrefix(url, transcript.AttachmentScheme)

	rows, err := f.repos.Attachments.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("添付 = %+v, want ID %s", rows, id)
	}
	if rows[0].Kind != attachment.KindImage || !strings.HasPrefix(rows[0].Filename, "image-") {
		t.Errorf("添付メタ = %+v", rows[0])
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), attachment.DirectoryName, rows[0].StorageKey)); err != nil {
		t.Errorf("原本が保存されていません: %v", err)
	}

	// 2 回目の同期で添付を増やさない。
	if _, err := s.Sync(t.Context()); err != nil {
		t.Fatalf("2 回目の同期に失敗しました: %v", err)
	}
	rows, err = f.repos.Attachments.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("同期のたびに添付が増えています: %+v", rows)
	}
}

// TestSyncKeepsUserDataURLImage は user メッセージの data URL を書き換えないことを確認する。
//
// 既存セッションの自動修復は行わない方針のため、対象は assistant だけに限定する。
func TestSyncKeepsUserDataURLImage(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	dataURL := pngDataURL(t)

	if _, err := s.Append(t.Context(), "", transcript.Message{
		Role: transcript.RoleUser,
		Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "過去の画像"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: dataURL}},
		),
	}); err != nil {
		t.Fatalf("同期に失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	parts := messages[0].Content.Parts()
	if len(parts) != 2 || parts[1].ImageURL.URL != dataURL {
		t.Fatalf("user の data URL が書き換えられています: %+v", parts)
	}
	rows, err := f.repos.Attachments.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("user の data URL を添付へ取り込んでいます: %+v", rows)
	}
}

// TestSyncRejectsBrokenAssistantImage は取り込めない画像を落として [harness] で知らせることを
// 確認する。
func TestSyncRejectsBrokenAssistantImage(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()

	if _, err := s.Append(t.Context(), "", transcript.Message{
		Role: transcript.RoleAssistant,
		Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "data:image/png;base64,AAAA"}},
		),
	}); err != nil {
		t.Fatalf("同期に失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	if len(messages) != 1 {
		t.Fatalf("メッセージ数 = %d, want 1（壊れた画像の assistant は落とす）", len(messages))
	}
	if messages[0].Role != transcript.RoleUser ||
		!strings.HasPrefix(messages[0].Content.Text(), "[harness] 画像を取り込めませんでした") {
		t.Fatalf("通知メッセージ = %+v", messages[0])
	}
	rows, err := f.repos.Attachments.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("壊れた画像の添付が残っています: %+v", rows)
	}
}

// TestSyncRejectsNonDataURLAssistantImage は data URL 以外の画像を落として知らせることを
// 確認する。形式不正な attachment:// も同じく落とす。
func TestSyncRejectsNonDataURLAssistantImage(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{name: "https", url: "https://example.com/picture.png"},
		{name: "不正な attachment", url: "attachment://123"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			s := f.createSession()

			if _, err := s.Append(t.Context(), "", transcript.Message{
				Role: transcript.RoleAssistant,
				Content: transcript.PartsContent(
					transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: test.url}},
				),
			}); err != nil {
				t.Fatalf("同期に失敗しました: %v", err)
			}

			messages := readMessages(t, s)
			if len(messages) != 1 || messages[0].Role != transcript.RoleUser ||
				!strings.HasPrefix(messages[0].Content.Text(), "[harness] 画像") {
				t.Fatalf("通知メッセージ = %+v", messages)
			}
			rows, err := f.repos.Attachments.ListBySession(t.Context(), s.ID())
			if err != nil {
				t.Fatalf("添付の一覧取得に失敗しました: %v", err)
			}
			if len(rows) != 0 {
				t.Fatalf("不正な画像の添付が残っています: %+v", rows)
			}
		})
	}
}

// TestSyncRejectsOversizeAssistantImage は上限を超える data URL を落として知らせることを
// 確認する。
func TestSyncRejectsOversizeAssistantImage(t *testing.T) {
	f := newFixture(t)
	f.cfg.Limits.AttachmentMaxBytes = 64
	s := f.createSession()

	if _, err := s.Append(t.Context(), "", transcript.Message{
		Role: transcript.RoleAssistant,
		Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: pngDataURL(t)}},
		),
	}); err != nil {
		t.Fatalf("同期に失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	if len(messages) != 1 || !strings.HasPrefix(messages[0].Content.Text(), "[harness] 画像を取り込めませんでした") {
		t.Fatalf("通知メッセージ = %+v", messages)
	}
	rows, err := f.repos.Attachments.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("上限超過の添付が残っています: %+v", rows)
	}
}

// TestSyncKeepsAssistantWithToolCallsWhenImageRejected は画像を落としても、ツール呼び出しを
// 持つ assistant は空の本文で残すことを確認する（wire では content が null になる）。
func TestSyncKeepsAssistantWithToolCallsWhenImageRejected(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()

	if _, err := s.Append(t.Context(), "", transcript.Message{
		Role: transcript.RoleAssistant,
		Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "data:image/png;base64,AAAA"}},
		),
		ToolCalls: []transcript.ToolCall{{
			ID: "call_1", Type: "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"},
		}},
	}); err != nil {
		t.Fatalf("同期に失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	if len(messages) != 2 {
		t.Fatalf("メッセージ数 = %d, want 2（assistant と通知）", len(messages))
	}
	if messages[0].Role != transcript.RoleAssistant || messages[0].Content.Text() != "" ||
		len(messages[0].ToolCalls) != 1 {
		t.Fatalf("assistant の内容 = %+v", messages[0])
	}
	if !strings.HasPrefix(messages[1].Content.Text(), "[harness] 画像を取り込めませんでした") {
		t.Fatalf("通知メッセージ = %+v", messages[1])
	}
}
