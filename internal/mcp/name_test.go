package mcp

import (
	"strings"
	"testing"
)

// TestBuildToolName は §12.5 の正規化を固定する。
func TestBuildToolName(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		server string
		tool   string
		want   string
	}{
		{
			name:   "通常",
			prefix: "github",
			server: "github",
			tool:   "search_code",
			want:   "mcp__github__search_code",
		},
		{
			name:   "ドットとスラッシュを置き換える",
			prefix: "my.server",
			server: "s",
			tool:   "repos/list",
			want:   "mcp__my_server__repos_list",
		},
		{
			name:   "prefix が空ならサーバ名を使う",
			prefix: "",
			server: "docs",
			tool:   "read",
			want:   "mcp__docs__read",
		},
		{
			name:   "ハイフンとアンダースコアは残す",
			prefix: "a-b_c",
			server: "s",
			tool:   "do-it_now",
			want:   "mcp__a-b_c__do-it_now",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := buildToolName(test.prefix, test.server, test.tool); got != test.want {
				t.Fatalf("buildToolName(%q, %q, %q) = %q, want %q",
					test.prefix, test.server, test.tool, got, test.want)
			}
		})
	}
}

// TestBuildToolNameTruncates は 64 文字超の短縮が決定的であることを固定する。
func TestBuildToolNameTruncates(t *testing.T) {
	long := strings.Repeat("a", 40)
	first := buildToolName(long, "server", strings.Repeat("b", 40))
	second := buildToolName(long, "server", strings.Repeat("b", 40))
	if first != second {
		t.Fatalf("同じ入力で名前が変わりました: %q と %q", first, second)
	}
	if len(first) != maxToolNameLength {
		t.Errorf("名前の長さ = %d, want %d: %q", len(first), maxToolNameLength, first)
	}
	if !strings.HasPrefix(first, "mcp__"+long[:20]) {
		t.Errorf("先頭が元の名前を保っていません: %q", first)
	}
	// 先頭 55 文字 + "-" + 8 桁のハッシュ。
	parts := strings.Split(first, "-")
	if len(parts) != 2 || len(parts[1]) != hashSuffixLength {
		t.Errorf("ハッシュ接尾辞の形式が想定と違います: %q", first)
	}

	// 別のツール名は別のハッシュになる。
	other := buildToolName(long, "server", strings.Repeat("c", 40))
	if first == other {
		t.Errorf("別のツール名で同じ名前になりました: %q", first)
	}
	for _, char := range first {
		if !isNameRune(char) {
			t.Errorf("正規化後の名前に使えない文字が残っています: %q", first)
			break
		}
	}
}

// isNameRune は名前で許される文字かを返す。
func isNameRune(char rune) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
		(char >= '0' && char <= '9') || char == '_' || char == '-'
}

// TestNameIndexOrder は並びが <prefix> → <tool> の昇順で決定的であることを固定する（R-MCP-5）。
func TestNameIndexOrder(t *testing.T) {
	sources := []nameSource{
		{server: "b", prefix: "zulu", tool: "alpha"},
		{server: "a", prefix: "alpha", tool: "two"},
		{server: "a", prefix: "alpha", tool: "one"},
		{server: "c", prefix: "Alpha", tool: "x"},
	}
	index, err := newNameIndex(sources)
	if err != nil {
		t.Fatalf("newNameIndex が失敗しました: %v", err)
	}
	want := []string{"mcp__Alpha__x", "mcp__alpha__one", "mcp__alpha__two", "mcp__zulu__alpha"}
	got := make([]string, 0, len(index.all))
	for _, name := range index.all {
		got = append(got, name.Full)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("並び = %v, want %v", got, want)
	}

	// 入力の順を変えても同じ並びになる（A46）。
	reversed := []nameSource{sources[3], sources[2], sources[1], sources[0]}
	again, err := newNameIndex(reversed)
	if err != nil {
		t.Fatalf("newNameIndex が失敗しました: %v", err)
	}
	for i, name := range again.all {
		if name.Full != index.all[i].Full {
			t.Fatalf("入力順で並びが変わりました: %v", again.all)
		}
	}
}

// TestNameIndexLookup は逆引きを固定する（§12.5）。
func TestNameIndexLookup(t *testing.T) {
	index, err := newNameIndex([]nameSource{{server: "docs", prefix: "docs", tool: "read.page"}})
	if err != nil {
		t.Fatalf("newNameIndex が失敗しました: %v", err)
	}
	found, ok := index.Lookup("mcp__docs__read_page")
	if !ok {
		t.Fatal("正規化済みの名前を引けませんでした")
	}
	if found.Server != "docs" || found.Tool != "read.page" {
		t.Errorf("逆引き = %+v, want サーバ docs / ツール read.page", found)
	}
	if _, ok := index.Lookup("mcp__docs__missing"); ok {
		t.Error("存在しない名前が引けました")
	}
}

// TestNameIndexCollision は MCP 同士の衝突が起動エラーになることを固定する（R-MCP-4）。
func TestNameIndexCollision(t *testing.T) {
	// prefix の "." と "_" は正規化で同じになるため衝突する。
	_, err := newNameIndex([]nameSource{
		{server: "a", prefix: "my.server", tool: "read"},
		{server: "b", prefix: "my_server", tool: "read"},
	})
	if err == nil {
		t.Fatal("衝突がエラーになりませんでした")
	}
	for _, want := range []string{"mcp__my_server__read", "a", "b"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("エラーメッセージに %q がありません: %v", want, err)
		}
	}
}

// TestCheckReservedName は組み込みツール名との衝突検査を固定する（R-MCP-4）。
func TestCheckReservedName(t *testing.T) {
	for _, name := range []string{"bash", "edit", "write"} {
		if err := checkReservedName(name); err == nil {
			t.Errorf("%q の衝突がエラーになりませんでした", name)
		}
	}
	if err := checkReservedName("mcp__docs__bash"); err != nil {
		t.Errorf("組み込みツール名と別の名前が衝突扱いになりました: %v", err)
	}
}
