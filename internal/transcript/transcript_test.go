package transcript_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/testutil"
	"freeman/internal/transcript"
)

// validConversation はツール呼び出しを含む正常な transcript。
const validConversation = `[
  {"role":"user","content":"一覧を出して"},
  {"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]},
  {"role":"tool","tool_call_id":"call_1","content":"exit code: 0"},
  {"role":"assistant","content":"完了しました"}
]`

func TestParseValidConversation(t *testing.T) {
	t.Parallel()
	messages, err := transcript.Parse([]byte(validConversation))
	if err != nil {
		t.Fatalf("Parse が失敗しました: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("メッセージ数 = %d, want 4", len(messages))
	}
	if messages[0].Role != transcript.RoleUser || messages[0].Content.Text() != "一覧を出して" {
		t.Errorf("先頭メッセージ = %+v", messages[0])
	}
	if len(messages[1].ToolCalls) != 1 || messages[1].ToolCalls[0].ID != "call_1" {
		t.Errorf("ツール呼び出し = %+v", messages[1].ToolCalls)
	}
	if messages[2].ToolCallID != "call_1" {
		t.Errorf("tool_call_id = %q, want call_1", messages[2].ToolCallID)
	}
}

func TestParseContentParts(t *testing.T) {
	t.Parallel()
	data := `[{"role":"user","content":[{"type":"text","text":"説明して"},{"type":"image_url","image_url":{"url":"attachment://img-1","detail":"auto"}}]}]`
	messages, err := transcript.Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse が失敗しました: %v", err)
	}
	if !messages[0].Content.IsParts() {
		t.Fatal("content が part 配列として解析されていません")
	}
	if messages[0].Content.Text() != "説明して" {
		t.Errorf("テキスト = %q", messages[0].Content.Text())
	}
	ids := transcript.AttachmentIDs(messages[0])
	if len(ids) != 1 || ids[0] != "img-1" {
		t.Errorf("添付 ID = %v, want [img-1]", ids)
	}
}

func TestParseCorrupt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		data string
	}{
		{name: "壊れた JSON", data: `[{"role":"user",`},
		{name: "トップレベルがオブジェクト", data: `{"role":"user","content":"x"}`},
		{name: "空オブジェクト", data: `{}`},
		{name: "null", data: `null`},
		{name: "role 欠落", data: `[{"content":"x"}]`},
		{name: "未知の role", data: `[{"role":"system","content":"x"}]`},
		{name: "user の content 欠落", data: `[{"role":"user"}]`},
		{name: "content がオブジェクト", data: `[{"role":"user","content":{"text":"x"}}]`},
		{name: "空の part 配列", data: `[{"role":"user","content":[]}]`},
		{name: "未知の part", data: `[{"role":"user","content":[{"type":"audio","text":"x"}]}]`},
		{name: "tool_call_id 欠落", data: `[{"role":"tool","content":"x"}]`},
		{name: "未定義の tool_call_id", data: `[{"role":"tool","tool_call_id":"call_x","content":"x"}]`},
		{name: "tool_call の id 欠落", data: `[{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"bash","arguments":"{}"}}]}]`},
		{name: "tool_call の arguments が JSON でない", data: `[{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"not json"}}]}]`},
		{name: "tool 結果の重複", data: `[{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"a"},{"role":"tool","tool_call_id":"c1","content":"b"}]`},
		{name: "assistant が空", data: `[{"role":"assistant","content":""}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := transcript.Parse([]byte(tt.data)); err == nil {
				t.Fatalf("Parse がエラーを返しませんでした: %s", tt.data)
			} else if !errors.Is(err, transcript.ErrCorrupt) {
				t.Errorf("err = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestIsNote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		role string
		text string
		want bool
	}{
		{name: "ステータス行", role: "user", text: "[turn 7] context 42.1k tokens", want: true},
		{name: "ハーネス通知", role: "user", text: "[harness] 上限に近づいています", want: true},
		{name: "通常の user", role: "user", text: "修正してください", want: false},
		{name: "assistant", role: "assistant", text: "[turn 7]", want: false},
		{name: "数字なし", role: "user", text: "[turn ] status", want: false},
		{name: "数字以外", role: "user", text: "[turn x] status", want: false},
		{name: "閉じ括弧なし", role: "user", text: "[turn 7 status", want: false},
		{name: "先頭空白", role: "user", text: " [harness] x", want: false},
		{name: "別のタグ", role: "user", text: "[note] x", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := transcript.IsNote(transcript.Message{Role: tt.role, Content: transcript.TextContent(tt.text)})
			if got != tt.want {
				t.Errorf("IsNote = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsHandoffSummary(t *testing.T) {
	t.Parallel()
	message := transcript.Message{
		Role:    transcript.RoleUser,
		Content: transcript.TextContent(transcript.HandoffSummaryPrefix + "- 要点"),
	}
	if !transcript.IsHandoffSummary(message) {
		t.Error("引き継ぎ要約ノートが IsHandoffSummary で true になりません")
	}
	if !transcript.IsNote(message) {
		t.Error("引き継ぎ要約ノートが IsNote で true になりません")
	}
	if transcript.IsHandoffSummary(transcript.Message{
		Role:    transcript.RoleUser,
		Content: transcript.TextContent("[harness] 古いツール出力を省略しました"),
	}) {
		t.Error("通常のハーネス通知が IsHandoffSummary で true になりました")
	}
	if transcript.IsHandoffSummary(transcript.Message{
		Role:    transcript.RoleAssistant,
		Content: transcript.TextContent(transcript.HandoffSummaryPrefix + "- 要点"),
	}) {
		t.Error("assistant ロールが IsHandoffSummary で true になりました")
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 12, 15, 3, 27, 0, 0, time.UTC)
	endedAt := startedAt.Add(time.Second)
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("こんにちは")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent(""), ToolCalls: []transcript.ToolCall{{
			ID: "call_1", Type: "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"pwd"}`},
		}}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok"), DurationMS: new(int64(850)), StartedAt: &startedAt, EndedAt: &endedAt},
	}
	data, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatalf("Marshal が失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"content": ""`) {
		t.Errorf("assistant の空 content が文字列で保存されていません:\n%s", data)
	}
	parsed, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("Marshal した内容を Parse できません: %v", err)
	}
	if len(parsed) != len(messages) {
		t.Fatalf("往復後のメッセージ数 = %d, want %d", len(parsed), len(messages))
	}
	if parsed[0].Content.Text() != "こんにちは" {
		t.Errorf("往復後の本文 = %q", parsed[0].Content.Text())
	}
	if parsed[2].DurationMS == nil || *parsed[2].DurationMS != 850 {
		t.Errorf("往復後の duration_ms = %v, want 850", parsed[2].DurationMS)
	}
	if parsed[2].StartedAt == nil || !parsed[2].StartedAt.Equal(startedAt) {
		t.Errorf("往復後の started_at = %v, want %v", parsed[2].StartedAt, startedAt)
	}
	if parsed[2].EndedAt == nil || !parsed[2].EndedAt.Equal(endedAt) {
		t.Errorf("往復後の ended_at = %v, want %v", parsed[2].EndedAt, endedAt)
	}
}

func TestWriteFileIsAtomicAndPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.json")
	data := []byte("[]\n")
	if err := transcript.WriteFile(path, data); err != nil {
		t.Fatalf("WriteFile が失敗しました: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("読み込みに失敗しました: %v", err)
	}
	if string(got) != string(data) {
		t.Errorf("内容 = %q, want %q", got, data)
	}
	testutil.AssertFileMode(t, path, 0o600)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir に失敗しました: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "transcript.json" {
		t.Errorf("一時ファイルが残っています: %v", entries)
	}
}

func TestFileReadMissing(t *testing.T) {
	t.Parallel()
	file := transcript.File{
		Path:         filepath.Join(t.TempDir(), "transcript.json"),
		LastGoodPath: filepath.Join(t.TempDir(), "transcript.last-good.json"),
	}
	if _, err := file.Read(); err == nil {
		t.Fatal("存在しないファイルでエラーになりませんでした")
	}
	if _, err := file.ReadLastGood(); err == nil {
		t.Fatal("存在しない last-good でエラーになりませんでした")
	}
}

// benchMessages はベンチマークの結果の退避先（最適化による削除を防ぐ）。
var benchMessages []transcript.Message

// benchmarkConversation は 40 メッセージ（ツール呼び出し 10 往復）の transcript を返す。
func benchmarkConversation() []byte {
	var builder strings.Builder
	builder.WriteString("[\n")
	for index := range 10 {
		if index > 0 {
			builder.WriteString(",\n")
		}
		builder.WriteString(`  {"role":"user","content":"一覧を出して"}`)
		builder.WriteString(",\n")
		builder.WriteString(`  {"role":"assistant","content":"","tool_calls":[{"id":"call_` +
			string(rune('a'+index)) + `","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}`)
		builder.WriteString(",\n")
		builder.WriteString(`  {"role":"tool","tool_call_id":"call_` + string(rune('a'+index)) + `","content":"exit code: 0"}`)
		builder.WriteString(",\n")
		builder.WriteString(`  {"role":"assistant","content":"完了しました"}`)
	}
	builder.WriteString("\n]")
	return []byte(builder.String())
}

// TestParseToolImageParts は tool メッセージの画像 part を許可することを確認する。
func TestParseToolImageParts(t *testing.T) {
	t.Parallel()
	data := `[
  {"role":"user","content":"スクリーンショットを撮って"},
  {"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"mcp__chrome__take_screenshot","arguments":"{}"}}]},
  {"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"[image: image/png, 3 bytes]"},{"type":"image_url","image_url":{"url":"attachment://img-1","detail":"auto"}}]},
  {"role":"assistant","content":"確認しました"}
]`
	messages, err := transcript.Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse が失敗しました: %v", err)
	}
	if !messages[2].Content.IsParts() {
		t.Fatal("tool の content が part 配列として解析されていません")
	}
	ids := transcript.AttachmentIDs(messages[2])
	if len(ids) != 1 || ids[0] != "img-1" {
		t.Errorf("添付 ID = %v, want [img-1]", ids)
	}
}

// BenchmarkParse は transcript の解析（検証を含む）のコストを測る。
func BenchmarkParse(b *testing.B) {
	data := benchmarkConversation()
	if _, err := transcript.Parse(data); err != nil {
		b.Fatalf("ベンチマーク用の transcript が不正です: %v", err)
	}
	for b.Loop() {
		messages, err := transcript.Parse(data)
		if err != nil {
			b.Fatalf("Parse が失敗しました: %v", err)
		}
		benchMessages = messages
	}
}
