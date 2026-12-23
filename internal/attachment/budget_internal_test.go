package attachment

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// storeUpload は 1 ファイルの multipart を作り、予算付きで受け付ける。
func storeUpload(
	t *testing.T, intake *Intake, budget *PixelBudget, filename string, content []byte,
) (*Stored, error) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("attachments[]", filename)
	if err != nil {
		t.Fatalf("multipart の作成に失敗しました: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("multipart への書き込みに失敗しました: %v", err)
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
		if removeErr := request.MultipartForm.RemoveAll(); removeErr != nil {
			t.Errorf("一時ファイルの削除に失敗しました: %v", removeErr)
		}
	})
	files := request.MultipartForm.File["attachments[]"]
	if len(files) != 1 {
		t.Fatalf("アップロードの件数が不正です: %d", len(files))
	}
	return intake.Store(files[0], budget)
}

// budgetPNG は指定サイズの PNG を返す（画素あたり 1 色だけで符号化を軽くする）。
func budgetPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	picture.Set(0, 0, color.RGBA{R: 0x22, G: 0x44, B: 0x66, A: 0xFF})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	return buffer.Bytes()
}

func TestPixelBudgetLimitsRequestTotal(t *testing.T) {
	t.Parallel()
	budget := NewPixelBudget()
	// 1 枚あたりの上限（16M 画素）ぴったりを 4 枚 = リクエスト合計の上限（64M 画素）。
	for index := range 4 {
		if err := budget.Consume(4000, 4000); err != nil {
			t.Fatalf("%d 枚目の画素が拒否されました: %v", index+1, err)
		}
	}
	if budget.used != MaxRequestImagePixels {
		t.Fatalf("合計画素 = %d, want %d", budget.used, MaxRequestImagePixels)
	}
	err := budget.Consume(1, 1)
	if err == nil {
		t.Fatal("リクエスト合計を超えた画素が受け付けられました")
	}
	message, ok := Message(err)
	if !ok || !strings.Contains(message, "合計") {
		t.Fatalf("拒否メッセージが不正です: %v", err)
	}

	// 予算が nil ならリクエスト合計の上限を適用しない。
	var unlimited *PixelBudget
	if err := unlimited.Consume(4000, 4000); err != nil {
		t.Fatalf("予算なしの画素が拒否されました: %v", err)
	}
}

func TestStoreConsumesPixelBudget(t *testing.T) {
	t.Parallel()
	intake := NewIntake(filepath.Join(t.TempDir(), DirectoryName), 0)
	budget := NewPixelBudget()
	picture := budgetPNG(t, 3, 2)
	if _, err := storeUpload(t, intake, budget, "picture.png", picture); err != nil {
		t.Fatalf("画像の受け付けに失敗しました: %v", err)
	}
	if budget.used != 6 {
		t.Fatalf("消費した画素 = %d, want 6", budget.used)
	}

	// 予算を使い切った状態では、画像全体のデコードより先に拒否する。
	exhausted := NewPixelBudget()
	exhausted.used = MaxRequestImagePixels - 1
	_, err := storeUpload(t, intake, exhausted, "picture.png", picture)
	if err == nil {
		t.Fatal("予算を超えた画像が受け付けられました")
	}
	if message, ok := Message(err); !ok || !strings.Contains(message, "合計") {
		t.Fatalf("拒否メッセージが不正です: %v", err)
	}
}

func TestStoreRejectsTruncatedImage(t *testing.T) {
	t.Parallel()
	intake := NewIntake(filepath.Join(t.TempDir(), DirectoryName), 0)
	picture := budgetPNG(t, 64, 64)
	truncated := picture[:len(picture)/2]
	_, err := storeUpload(t, intake, NewPixelBudget(), "picture.png", truncated)
	if err == nil {
		t.Fatal("途中で切れた画像が受け付けられました")
	}
	if message, ok := Message(err); !ok || !strings.Contains(message, "読み込めませんでした") {
		t.Fatalf("拒否メッセージが不正です: %v", err)
	}
}
