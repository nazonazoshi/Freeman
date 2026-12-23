package attachment_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"freeman/internal/attachment"
)

// TestParseDataURL は data URL の復号と拒否を確認する。
func TestParseDataURL(t *testing.T) {
	t.Parallel()
	content := pngImage(t, 2, 2)
	encoded := base64.StdEncoding.EncodeToString(content)
	tests := []struct {
		name     string
		raw      string
		wantMIME string
		wantErr  bool
	}{
		{
			name:     "PNG",
			raw:      "data:image/png;base64," + encoded,
			wantMIME: "image/png",
		},
		{
			name:    "data URL ではない",
			raw:     "attachment://abc",
			wantErr: true,
		},
		{
			name:    "base64 ではない",
			raw:     "data:image/png," + encoded,
			wantErr: true,
		},
		{
			name:    "画像以外",
			raw:     "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte("hello")),
			wantErr: true,
		},
		{
			name:    "壊れた base64",
			raw:     "data:image/png;base64,!!!!",
			wantErr: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			mimeType, got, err := attachment.ParseDataURL(test.raw)
			if test.wantErr {
				if err == nil {
					t.Fatalf("エラーになるべきです: %s", test.raw)
				}
				if _, ok := attachment.Message(err); !ok {
					t.Fatalf("利用者向けの拒否エラーではありません: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("復号に失敗しました: %v", err)
			}
			if mimeType != test.wantMIME {
				t.Errorf("MIME = %q, want %q", mimeType, test.wantMIME)
			}
			if string(got) != string(content) {
				t.Error("復号した内容が一致しません")
			}
		})
	}
}

// TestDataURLFilename は取り込んだ画像の表示名を確認する。
func TestDataURLFilename(t *testing.T) {
	t.Parallel()
	content := pngImage(t, 3, 2)
	filename, ok := attachment.DataURLFilename("image/png", content)
	if !ok {
		t.Fatal("ファイル名を作れませんでした")
	}
	if !strings.HasPrefix(filename, "image-") || !strings.HasSuffix(filename, ".png") {
		t.Errorf("ファイル名 = %q, want image-<8hex>.png", filename)
	}
	if len(filename) != len("image-")+8+len(".png") {
		t.Errorf("ファイル名の長さが不正です: %q", filename)
	}

	again, _ := attachment.DataURLFilename("image/png", content)
	if again != filename {
		t.Errorf("同じ内容でファイル名が変わりました: %q != %q", again, filename)
	}
}

// TestStoreBytes はメモリ上の画像を検証して保存することを確認する。
func TestStoreBytes(t *testing.T) {
	t.Parallel()
	intake := attachment.NewIntake(t.TempDir(), 0)
	stored, err := intake.StoreBytes("image-0123abcd.png", pngImage(t, 2, 2), attachment.NewPixelBudget())
	if err != nil {
		t.Fatalf("保存に失敗しました: %v", err)
	}
	if stored.Kind != attachment.KindImage || stored.Filename != "image-0123abcd.png" {
		t.Errorf("保存結果 = %+v", stored)
	}
	if stored.Width == nil || stored.Height == nil || *stored.Width != 2 || *stored.Height != 2 {
		t.Errorf("寸法 = %v x %v, want 2 x 2", stored.Width, stored.Height)
	}

	// 拡張子と内容が一致しないものは拒否する。
	if _, err := intake.StoreBytes("image-0123abcd.gif", pngImage(t, 2, 2), attachment.NewPixelBudget()); err == nil {
		t.Fatal("内容と拡張子の不一致は拒否されるべきです")
	}
}
