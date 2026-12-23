// Package prompt はシステムプロンプトの埋め込みと、初回ユーザーメッセージへ前置する
// <context> ブロックの生成を担う（docs/機能仕様書.md §4.6）。
//
// システムプロンプトはセッション開始時に 1 回だけプレースホルダを置換し、以降は再構築しない
// （R-PRM-1 / R-PRM-5）。戦略・ワークフロー・ツール一覧は本文に書かず、ツールは API の
// tools で渡す（R-PRM-2）。
package prompt

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// プレースホルダと既定値。
const (
	// transcriptPathPlaceholder は transcript.json の絶対パスへ置換する。
	transcriptPathPlaceholder = "{transcript_path}"
	// imagePartPlaceholder は画像の content part 表記へ置換する。
	imagePartPlaceholder = "{image_part}"
	// defaultImagePart は Chat Completions 固定の image_url part 表記。
	defaultImagePart = `an image_url content part ({"type":"image_url","image_url":{"url":"..."}})`
	// agentsFileName はプロジェクトの指示ファイル名。
	agentsFileName = "AGENTS.md"
	// agentsMaxChars は 1 ファイルあたりの打ち切り文字数（R-PRM-3）。
	agentsMaxChars = 40000
)

// promptSource は埋め込みプロンプト本文。
//
//go:embed prompt.md
var promptSource string

// Options はシステムプロンプトの組み立て入力。
type Options struct {
	// TranscriptPath はセッションの transcript.json の絶対パス。
	TranscriptPath string
	// ImagePart は {image_part} の置換文言。空なら Chat Completions の表記。
	ImagePart string
	// AppendPrompt は末尾へ足すユーザー設定の追記本文（R-PRM-6）。空なら足さない。
	AppendPrompt string
}

// System は置換済みのシステムプロンプトを返す。セッション開始時に 1 回だけ呼ぶ。
//
// TranscriptPath が空ならエラーを返す（未置換のプロンプトを送らない）。
func System(opts Options) (string, error) {
	path := strings.TrimSpace(opts.TranscriptPath)
	if path == "" {
		return "", fmt.Errorf("transcript のパスが空です")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("transcript のパスが絶対パスではありません: %s", path)
	}
	imagePart := strings.TrimSpace(opts.ImagePart)
	if imagePart == "" {
		imagePart = defaultImagePart
	}

	text := strings.ReplaceAll(promptSource, transcriptPathPlaceholder, path)
	text = strings.ReplaceAll(text, imagePartPlaceholder, imagePart)
	// 利用者の追記は末尾に置く。append-system-prompt と同じ意味論で、
	// 「組み込みの本文＋利用者の追加指示」の順に読ませる。
	if appendPrompt := strings.TrimSpace(opts.AppendPrompt); appendPrompt != "" {
		text = strings.TrimRight(text, "\n") + "\n\n" + appendPrompt + "\n"
	}
	if strings.Contains(text, transcriptPathPlaceholder) || strings.Contains(text, imagePartPlaceholder) {
		return "", fmt.Errorf("システムプロンプトに未置換のプレースホルダが残っています")
	}
	return text, nil
}

// ContextOptions は初回 <context> ブロックの入力。
type ContextOptions struct {
	// CWD はセッションの作業ディレクトリ。プロジェクト AGENTS.md の探索先。
	CWD string
	// SessionID はセッション ID。
	SessionID string
	// Provider はプロファイル名。
	Provider string
	// Model はモデル ID。
	Model string
	// TranscriptPath は transcript.json の絶対パス。
	TranscriptPath string
	// ParentSession は親セッション ID。子セッションのときだけ指定する（R-SUB-16）。
	// 親の transcript のパスは渡さない（D-SUB-9）。
	ParentSession string
	// Now は環境情報の日時。ゼロなら time.Now。
	Now time.Time
}

// Context は初回ユーザーメッセージへ前置する <context> ブロックを返す（R-PRM-3）。
//
// 環境情報とプロジェクト AGENTS.md を含める。信頼判定なしで読み、40,000 文字で打ち切り、
// 全文パスを付ける。AGENTS.md は任意なので、無い場合は節を足さない。その他の読み込み失敗は
// 理由を書くだけでターンを止めない。ブロック内の文言はモデル向けの英語に統一する
// （UI の表示言語には依存しない）。
// ユーザー AGENTS.md（$FREEMAN_HOME/AGENTS.md）は読まない。追加の指示は
// システムプロンプト末尾の追記（R-PRM-6）で扱う。
func Context(opts ContextOptions) string {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	var builder strings.Builder
	builder.WriteString("<context>\n")
	builder.WriteString("## Environment\n")
	fmt.Fprintf(&builder, "- cwd: %s\n", fallback(opts.CWD, "(unknown)"))
	fmt.Fprintf(&builder, "- date: %s\n", now.Format("2006-01-02 15:04:05 MST"))
	fmt.Fprintf(&builder, "- platform: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&builder, "- session: %s\n", fallback(opts.SessionID, "(unknown)"))
	// 子セッションは親の ID を載せる。親の transcript のパスは載せない（D-SUB-9）。
	if parent := strings.TrimSpace(opts.ParentSession); parent != "" {
		fmt.Fprintf(&builder, "- parent_session: %s\n", parent)
	}
	fmt.Fprintf(&builder, "- provider: %s\n", fallback(opts.Provider, "(unknown)"))
	fmt.Fprintf(&builder, "- model: %s\n", fallback(opts.Model, "(unknown)"))
	fmt.Fprintf(&builder, "- transcript: %s\n", fallback(opts.TranscriptPath, "(unknown)"))

	writeAgentFile(&builder, agentsFile(opts.CWD))
	builder.WriteString("</context>")
	return builder.String()
}

// agentsFile は指定ディレクトリの AGENTS.md のパスを返す。ディレクトリが空なら空文字。
func agentsFile(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, agentsFileName)
}

// writeAgentFile は AGENTS.md の本文を 40,000 文字まで書く。
//
// AGENTS.md は任意のファイルなので、存在しない場合は何も書かない（エラー注記も出さない）。
// 存在するのに読めない場合だけ、モデル向けの英語で理由を書く。
func writeAgentFile(builder *strings.Builder, path string) {
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	builder.WriteString("\n")
	fmt.Fprintf(builder, "## %s\n", path)
	if err != nil {
		fmt.Fprintf(builder, "(could not read file: %v)\n", err)
		return
	}
	content := string(data)
	truncated := false
	if runes := []rune(content); len(runes) > agentsMaxChars {
		content = string(runes[:agentsMaxChars])
		truncated = true
	}
	builder.WriteString("```\n")
	builder.WriteString(strings.TrimRight(content, "\n"))
	builder.WriteString("\n```\n")
	if truncated {
		fmt.Fprintf(builder, "…[truncated at %d characters; full file: %s]\n", agentsMaxChars, path)
	}
}

// fallback は空文字なら代替値を返す。
func fallback(value, alternative string) string {
	if strings.TrimSpace(value) == "" {
		return alternative
	}
	return value
}
