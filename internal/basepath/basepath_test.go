package basepath

import "testing"

func TestNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "空文字はルート", raw: "", want: ""},
		{name: "スラッシュはルート", raw: "/", want: ""},
		{name: "先頭スラッシュを補完", raw: "freeman", want: "/freeman"},
		{name: "末尾スラッシュを除去", raw: "/freeman/", want: "/freeman"},
		{name: "数字と記号", raw: "/app_1-2", want: "/app_1-2"},
		{name: "大文字は拒否", raw: "/Freeman", wantErr: true},
		{name: "多階層は拒否", raw: "/a/b", wantErr: true},
		{name: "空白は拒否", raw: "/a b", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Normalize(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Normalize(%q) = %q, want error", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Normalize(%q) が失敗しました: %v", tt.raw, err)
			}
			if got != tt.want {
				t.Errorf("Normalize(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		base, path, want string
	}{
		{base: "", path: "/", want: "/"},
		{base: "", path: "/healthz", want: "/healthz"},
		{base: "/sub", path: "/", want: "/sub/"},
		{base: "/sub", path: "/sessions", want: "/sub/sessions"},
		{base: "/sub", path: "assets/style.css", want: "/sub/assets/style.css"},
	}
	for _, tt := range tests {
		if got := Join(tt.base, tt.path); got != tt.want {
			t.Errorf("Join(%q, %q) = %q, want %q", tt.base, tt.path, got, tt.want)
		}
	}
}

func TestCookiePath(t *testing.T) {
	t.Parallel()
	if got := CookiePath(""); got != "/" {
		t.Errorf("CookiePath(\"\") = %q, want /", got)
	}
	if got := CookiePath("/sub"); got != "/sub/" {
		t.Errorf("CookiePath(\"/sub\") = %q, want /sub/", got)
	}
}
