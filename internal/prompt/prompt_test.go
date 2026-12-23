package prompt_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/prompt"
)

// TestSystemReplacesPlaceholders は R-PRM-1 の置換と、未置換プレースホルダの不在を確認する。
func TestSystemReplacesPlaceholders(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".freeman", "sessions", "s1", "transcript.json")
	system, err := prompt.System(prompt.Options{TranscriptPath: path})
	if err != nil {
		t.Fatalf("System に失敗しました: %v", err)
	}
	// パスと image part のプレースホルダは本文から外れた（専用ツールで扱う）。
	// 互換のため置換機構自体は残すが、本文に埋める対象は無い。
	_ = path
	// 画像は専用ツールで足すため、パスや part 表記の直接指示は本文に無い。
	for _, bannedPh := range []string{"most recent assistant message", "image_url content part"} {
		if strings.Contains(system, bannedPh) {
			t.Errorf("旧来の画像直接編集の指示 %q が残っています: %s", bannedPh, system)
		}
	}
	// 推敲版の要点: ターン終了のみ。履歴ツールは tool_search 経由で発見する。
	for _, want := range []string{
		"reply with text and no tool calls",
	} {
		if !strings.Contains(strings.Join(strings.Fields(system), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("推敲版の要点 %q がありません", want)
		}
	}
	for _, placeholder := range []string{"{transcript_path}", "{image_part}"} {
		if strings.Contains(system, placeholder) {
			t.Errorf("未置換のプレースホルダ %s が残っています", placeholder)
		}
	}
	// R-PRM-2: 本文にツール名やワークフローを書かない。
	for _, banned := range []string{"bash", "workflow", "tools:"} {
		if strings.Contains(strings.ToLower(system), banned) {
			t.Errorf("システムプロンプトに %q が含まれています（R-PRM-2）", banned)
		}
	}
}

// TestSystemHasNoProgressSection は R-PRM-4（進捗は harness ノートだけ）を確認する。
func TestSystemHasNoProgressSection(t *testing.T) {
	base, err := prompt.System(prompt.Options{TranscriptPath: filepath.Join(t.TempDir(), "t.json")})
	if err != nil {
		t.Fatalf("System に失敗しました: %v", err)
	}
	if strings.Contains(base, "## Progress updates") {
		t.Error("システムプロンプトに進捗節が残っています")
	}
}

// TestSystemAppendsUserPrompt は R-PRM-6 を確認する。
func TestSystemAppendsUserPrompt(t *testing.T) {
	base, err := prompt.System(prompt.Options{TranscriptPath: filepath.Join(t.TempDir(), "t.json")})
	if err != nil {
		t.Fatalf("System に失敗しました: %v", err)
	}
	withAppend, err := prompt.System(prompt.Options{
		TranscriptPath: filepath.Join(t.TempDir(), "t.json"),
		AppendPrompt:   "\n回答は日本語で行う。\n",
	})
	if err != nil {
		t.Fatalf("System に失敗しました: %v", err)
	}
	if !strings.HasPrefix(withAppend, strings.TrimRight(base, "\n")) {
		t.Error("追記がプロンプト末尾に置かれていません")
	}
	if !strings.HasSuffix(withAppend, "回答は日本語で行う。\n") {
		t.Errorf("追記の本文が末尾にありません: %s", withAppend)
	}

	// 空白だけの追記は何も足さない。
	blank, err := prompt.System(prompt.Options{TranscriptPath: filepath.Join(t.TempDir(), "t.json"), AppendPrompt: " \n\t"})
	if err != nil {
		t.Fatalf("System に失敗しました: %v", err)
	}
	if blank != base {
		t.Error("空白だけの追記でプロンプトが変わりました")
	}
}

// TestSystemRejectsMissingTranscriptPath はパス未指定を拒否することを確認する。
func TestSystemRejectsMissingTranscriptPath(t *testing.T) {
	if _, err := prompt.System(prompt.Options{}); err == nil {
		t.Fatal("transcript のパス未指定が拒否されていません")
	}
	if _, err := prompt.System(prompt.Options{TranscriptPath: "relative/transcript.json"}); err == nil {
		t.Fatal("相対パスが拒否されていません")
	}
}

// TestContextIncludesEnvironmentAndProjectAGENTS は R-PRM-3 を確認する。
//
// ユーザー AGENTS.md（$FREEMAN_HOME/AGENTS.md）は読まない。
func TestContextIncludesEnvironmentAndProjectAGENTS(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("ユーザーの指示\n"), 0o600); err != nil {
		t.Fatalf("ユーザー AGENTS.md を作成できませんでした: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("プロジェクトの指示\n"), 0o600); err != nil {
		t.Fatalf("プロジェクト AGENTS.md を作成できませんでした: %v", err)
	}

	block := prompt.Context(prompt.ContextOptions{
		CWD:            cwd,
		SessionID:      "ses_20260101-000000-abcdef12",
		Provider:       "opencode-go",
		Model:          "kimi-k3",
		TranscriptPath: filepath.Join(home, "sessions", "s1", "transcript.json"),
		Now:            time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC),
	})

	if !strings.HasPrefix(block, "<context>") || !strings.HasSuffix(block, "</context>") {
		t.Fatalf("<context> ブロックになっていません: %s", block)
	}
	wants := []string{
		"cwd: " + cwd,
		"date: 2026-01-01 09:00:00 UTC",
		"session: ses_20260101-000000-abcdef12",
		"provider: opencode-go",
		"model: kimi-k3",
		filepath.Join(cwd, "AGENTS.md"),
		"プロジェクトの指示",
	}
	for _, want := range wants {
		if !strings.Contains(block, want) {
			t.Errorf("ブロックに %q がありません: %s", want, block)
		}
	}
	for _, banned := range []string{filepath.Join(home, "AGENTS.md"), "ユーザーの指示"} {
		if strings.Contains(block, banned) {
			t.Errorf("ブロックに %q が入っています（ユーザー AGENTS.md は読まない）", banned)
		}
	}
}

// TestContextTruncatesAGENTSAndKeepsFullPath は 40,000 文字打ち切りと全文パスを確認する。
func TestContextTruncatesAGENTSAndKeepsFullPath(t *testing.T) {
	cwd := t.TempDir()
	long := strings.Repeat("あ", 40050)
	path := filepath.Join(cwd, "AGENTS.md")
	if err := os.WriteFile(path, []byte(long), 0o600); err != nil {
		t.Fatalf("AGENTS.md を作成できませんでした: %v", err)
	}

	block := prompt.Context(prompt.ContextOptions{CWD: cwd})
	if count := strings.Count(block, "あ"); count != 40000 {
		t.Errorf("打ち切り後の文字数 = %d, want 40000", count)
	}
	if !strings.Contains(block, "truncated at 40000 characters; full file: "+path) {
		t.Errorf("打ち切りの表示と全文パスがありません: %s", block[maxInt(0, len(block)-200):])
	}
}

// TestContextOmitsMissingAGENTS は無い AGENTS.md を節ごと省略することを確認する。
//
// AGENTS.md は任意なので、存在しないことはエラーでも注記でもない。
func TestContextOmitsMissingAGENTS(t *testing.T) {
	cwd := t.TempDir()
	block := prompt.Context(prompt.ContextOptions{CWD: cwd})
	path := filepath.Join(cwd, "AGENTS.md")
	if strings.Contains(block, path) {
		t.Errorf("無い AGENTS.md の節が入っています: %s", block)
	}
	for _, banned := range []string{"読み込めませんでした", "could not read", "not found"} {
		if strings.Contains(block, banned) {
			t.Errorf("無い AGENTS.md に注記が入っています（%q）: %s", banned, block)
		}
	}
}

// TestContextNotesUnreadableAGENTSInEnglish は読めない AGENTS.md の注記が英語であることを確認する。
//
// AGENTS.md と同じ名前のディレクトリを置き、存在するが読めない状態を作る。
// <context> ブロックはモデル向けの英語なので、日本語の注記を出さない。
func TestContextNotesUnreadableAGENTSInEnglish(t *testing.T) {
	cwd := t.TempDir()
	path := filepath.Join(cwd, "AGENTS.md")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("AGENTS.md ディレクトリを作成できませんでした: %v", err)
	}
	block := prompt.Context(prompt.ContextOptions{CWD: cwd})
	if !strings.Contains(block, path) {
		t.Errorf("プロジェクト AGENTS.md のパスがありません: %s", block)
	}
	if !strings.Contains(block, "could not read file") {
		t.Errorf("読み込み失敗の英語注記がありません: %s", block)
	}
	if strings.Contains(block, "読み込めませんでした") {
		t.Errorf("読み込み失敗の注記が日本語です: %s", block)
	}
}

// maxInt は大きい方を返す。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
