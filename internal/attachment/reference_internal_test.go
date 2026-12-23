package attachment

import (
	"strings"
	"testing"
)

func TestReferenceIDFormat(t *testing.T) {
	t.Parallel()
	uuid := "0b6f9d3e-2f4a-4c7b-9f1d-6a1c2b3d4e5f"
	hexID := strings.Repeat("ab", 16)

	tests := []struct {
		name   string
		text   string
		wantID string
		wantOK bool
	}{
		{name: "UUID", text: "attachment://" + uuid, wantID: uuid, wantOK: true},
		{name: "前後の空白", text: "  attachment://" + uuid + "\n", wantID: uuid, wantOK: true},
		{name: "32 桁の 16 進", text: "attachment://" + hexID, wantID: hexID, wantOK: true},
		{name: "短い ID", text: "attachment://image-id"},
		{name: "ID なし", text: "attachment://"},
		{name: "本文中の参照", text: "attachment://" + uuid + " を確認しました"},
		{name: "ID の前後に余計な文字", text: "attachment://" + uuid + "x"},
		{name: "33 桁の 16 進", text: "attachment://" + hexID + "a"},
		{name: "参照でない文字列", text: "attachment"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			id, ok := ReferenceID(test.text)
			if ok != test.wantOK || id != test.wantID {
				t.Errorf("ReferenceID(%q) = (%q, %v), want (%q, %v)",
					test.text, id, ok, test.wantID, test.wantOK)
			}
		})
	}
}

func TestFindReferences(t *testing.T) {
	t.Parallel()
	first := "0b6f9d3e-2f4a-4c7b-9f1d-6a1c2b3d4e5f"
	second := "7c1e2d3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
	hexID := strings.Repeat("cd", 16)

	tests := []struct {
		name string
		text string
		want []string
	}{
		{name: "文中", text: "画像 attachment://" + first + " を確認しました", want: []string{first}},
		{name: "文末", text: "画像 attachment://" + first, want: []string{first}},
		{name: "日本語に隣接", text: "画像はattachment://" + first + "です", want: []string{first}},
		{name: "括弧で囲む", text: "(attachment://" + first + ")", want: []string{first}},
		{name: "複数", text: "attachment://" + first + " と attachment://" + second,
			want: []string{first, second}},
		{name: "16 進 ID", text: "attachment://" + hexID + " を確認", want: []string{hexID}},
		{name: "URL の一部", text: "https://example.com/attachment://" + first},
		{name: "より長い識別子の一部", text: "xattachment://" + first},
		{name: "33 桁の 16 進", text: "attachment://" + hexID + "a を確認"},
		{name: "短すぎる ID", text: "attachment://abc を確認"},
		{name: "ID の後ろに文字が続く", text: "attachment://" + first + ".png です"},
		{name: "参照なし", text: "参照はありません"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := make([]string, 0, len(test.want))
			for _, reference := range findReferences(test.text) {
				got = append(got, reference.id)
				if reference.start < 0 || reference.end > len(test.text) ||
					test.text[reference.start:reference.end] != "attachment://"+reference.id {
					t.Fatalf("参照の範囲が不正です: %+v", reference)
				}
			}
			if len(got) != len(test.want) {
				t.Fatalf("findReferences(%q) = %v, want %v", test.text, got, test.want)
			}
			for index, want := range test.want {
				if got[index] != want {
					t.Fatalf("findReferences(%q)[%d] = %q, want %q",
						test.text, index, got[index], want)
				}
			}
		})
	}
}
