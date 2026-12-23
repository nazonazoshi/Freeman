package chat_test

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"freeman/internal/apperr"
	"freeman/internal/attachment"
)

// uploadFile は 1 リクエストに含めるファイル。
type uploadFile struct {
	name    string
	content []byte
}

// multipartFiles は 1 リクエスト分の multipart を作り、FileHeader を返す。
func multipartFiles(t *testing.T, files ...uploadFile) []*multipart.FileHeader {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, file := range files {
		part, err := writer.CreateFormFile("attachments[]", file.name)
		if err != nil {
			t.Fatalf("multipart の作成に失敗しました: %v", err)
		}
		if _, err := part.Write(file.content); err != nil {
			t.Fatalf("multipart への書き込みに失敗しました: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("multipart のクローズに失敗しました: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if err := request.ParseMultipartForm(1 << 20); err != nil {
		t.Fatalf("multipart の解析に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		if err := request.MultipartForm.RemoveAll(); err != nil {
			t.Errorf("一時ファイルの削除に失敗しました: %v", err)
		}
	})
	return request.MultipartForm.File["attachments[]"]
}

// pngUpload は指定サイズの PNG を返す。
func pngUpload(t *testing.T, width, height int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	picture.Set(0, 0, color.RGBA{R: 0x33, G: 0x55, B: 0x77, A: 0xFF})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	return buffer.Bytes()
}

// storedFiles はセッションの原本ファイル名を返す。
func storedFiles(t *testing.T, f *fixture, sessionID string) []string {
	t.Helper()
	directory := filepath.Join(f.sessions.SessionDir(sessionID), attachment.DirectoryName)
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		t.Fatalf("添付ディレクトリの読み込みに失敗しました: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestUploadAttachmentsRollsBackPartialFailure は複数ファイルの途中失敗で
// 作成済みのメタと原本を巻き戻すことを固定する（孤児を残さない）。
func TestUploadAttachmentsRollsBackPartialFailure(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	sess := f.createSession("model-a")
	ctx := t.Context()

	files := multipartFiles(t,
		uploadFile{name: "picture.png", content: pngUpload(t, 2, 2)},
		// 拡張子と内容が一致しないため 2 件目は拒否される。
		uploadFile{name: "memo.gif", content: pngUpload(t, 2, 2)},
	)
	rows, err := f.service.UploadAttachments(ctx, sess.ID(), files)
	if err == nil {
		t.Fatalf("2 件目は拒否されるべきです: %+v", rows)
	}
	if rows != nil {
		t.Fatalf("拒否時に添付を返してはいけません: %+v", rows)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Fatalf("エラー = %v, want 422", err)
	}

	// 1 件目のメタと原本も残らない。
	stored, listErr := f.repos.Attachments.ListBySession(ctx, sess.ID())
	if listErr != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", listErr)
	}
	if len(stored) != 0 {
		t.Fatalf("孤児のメタが残っています: %+v", stored)
	}
	if names := storedFiles(t, f, sess.ID()); len(names) != 0 {
		t.Fatalf("孤児の原本が残っています: %v", names)
	}
}

// TestUploadAttachmentsAcceptsMultipleFiles は複数ファイルの受け付けを固定する。
func TestUploadAttachmentsAcceptsMultipleFiles(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	sess := f.createSession("model-a")
	ctx := t.Context()

	files := multipartFiles(t,
		uploadFile{name: "picture.png", content: pngUpload(t, 3, 2)},
		uploadFile{name: "memo.md", content: []byte("# 見出し\n本文")},
	)
	rows, err := f.service.UploadAttachments(ctx, sess.ID(), files)
	if err != nil {
		t.Fatalf("添付の受け付けに失敗しました: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("添付数 = %d, want 2", len(rows))
	}
	if rows[0].Kind != attachment.KindImage || rows[1].Kind != attachment.KindText {
		t.Fatalf("添付の種類が不正です: %+v", rows)
	}
	stored, err := f.repos.Attachments.ListBySession(ctx, sess.ID())
	if err != nil {
		t.Fatalf("添付の一覧取得に失敗しました: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("保存された添付数 = %d, want 2", len(stored))
	}
	if names := storedFiles(t, f, sess.ID()); len(names) != 2 {
		t.Fatalf("原本数 = %d, want 2: %v", len(names), names)
	}
}
