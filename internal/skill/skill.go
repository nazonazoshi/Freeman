// Package skill は $FREEMAN_HOME/skills 配下のスキルを
// tool_search → tool_invoke で辿れるツールとして登録する。
//
// スキルの形式は Agent Skills 規格（agentskills.io の Specification）に準拠する。
// 1スキル = 1ディレクトリで、ディレクトリ直下の SKILL.md が必須である。
// SKILL.md は YAML frontmatter（name / description が必須）と Markdown 本文からなる。
// name はディレクトリ名と一致しなければならず、英小文字・数字・ハイフンだけからなる。
//
// スキルの本文は go:embed でバイナリに埋め込み、起動時に $FREEMAN_HOME/skills へ
// 展開する。組み込みツールは bash / edit / write だけというコンセプトを守るため、
// スキルツールは公開一覧へ載せず、検索索引からだけ辿れるようにする。
// ツール実行時は frontmatter を除いた本文だけを返す（規格のクライアントが
// 本文を指示として読み込むのに合わせる）。scripts/ や references/ 等の
// 補助ファイルはツール結果には含めない。本文から参照される場合は
// 展開先ディレクトリの実ファイルを bash 等で読むこと。
//
// 展開方針は名前空間で分かれる。
//   - "freeman-" で始まるスキル（埋め込みスキル）はバイナリ専有の名前空間とし、
//     起動時に home/skills/freeman-* を削除してから展開する（常に上書きし、
//     埋め込み側に無いディレクトリ・ファイルも残さない）。利用者が編集・追加した
//     freeman-* の内容は次回起動時に失われる。
//   - それ以外のスキルは上書きしない。利用者やエージェントが home 側で書き換えた
//     内容を優先する。
package skill

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"freeman/internal/tool"
)

// embedded は internal/skill/docs 配下のスキル本文。
// パスは "<スキル名>/SKILL.md" 形式。
//
//go:embed docs
var embedded embed.FS

// DirName は home 直下のスキル展開先ディレクトリ名。
const DirName = "skills"

// SkillFileName はスキル定義ファイル名（Agent Skills 規格で必須）。
const SkillFileName = "SKILL.md"

// ToolNamePrefix はスキルから作るツール名のプレフィックス。
const ToolNamePrefix = "skill_"

// managedPrefix はバイナリ専有のスキル名前空間。
// この接頭辞で始まる home/skills 直下のエントリは起動時に削除・再展開する。
const managedPrefix = "freeman-"

// スキル名・説明文の上限（Agent Skills 規格）。
const (
	maxSkillNameLength   = 64
	maxDescriptionLength = 1024
	maxToolNameLength    = 64
	hashSuffixLength     = 8
)

// Deploy は埋め込みスキルを home/skills へ展開する。
//
// "freeman-" で始まる名前空間はバイナリ専有として扱い、展開前に
// home/skills/freeman-*（埋め込み側に無いディレクトリ・ファイルを含む）を
// 削除してから再展開する。それ以外のスキルは既存ファイルを上書きしない。
func Deploy(home string) error {
	return deployFrom(embedded, "docs", home)
}

// deployFrom は指定した FS の base 配下を home/skills へ展開する。
// テストから非 freeman- スキルの非上書き等を検証するための内部ヘルパー。
func deployFrom(fsys fs.FS, base, home string) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("home が空です")
	}
	root := filepath.Join(home, DirName)
	if err := removeManagedEntries(root); err != nil {
		return err
	}
	return fs.WalkDir(fsys, base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return fmt.Errorf("埋め込みスキルの読み込みに失敗しました: %s: %w", path, err)
		}
		rel, err := filepath.Rel(filepath.FromSlash(base), filepath.FromSlash(path))
		if err != nil {
			return err
		}
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("スキルディレクトリの作成に失敗しました: %s: %w", filepath.Dir(dst), err)
		}
		skillDir := rel
		if idx := strings.IndexRune(rel, filepath.Separator); idx >= 0 {
			skillDir = rel[:idx]
		}
		if !strings.HasPrefix(skillDir, managedPrefix) {
			if _, err := os.Stat(dst); err == nil {
				// freeman- 以外の既存ファイルは利用者・エージェントが書き換えた可能性があるため残す。
				return nil
			}
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return fmt.Errorf("スキルの展開に失敗しました: %s: %w", dst, err)
		}
		return nil
	})
}

// removeManagedEntries は root 直下の freeman-* エントリを削除する。
// os.RemoveAll はシンボリックリンクを辿らずリンク自体を削除し、存在しないパスでも nil を返す。
func removeManagedEntries(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("スキルディレクトリの読み込みに失敗しました: %s: %w", root, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, managedPrefix) {
			continue
		}
		target := filepath.Join(root, name)
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("管理対象スキルの削除に失敗しました: %s: %w", target, err)
		}
	}
	return nil
}

// Load は home/skills 配下のスキルディレクトリを走査してツールを作る。
//
// スキルディレクトリの直下にある SKILL.md を定義として読み、frontmatter の
// name からツール名 skill_<name> を作る。並びはディレクトリ名の辞書順で固定する。
//
// SKILL.md が無いディレクトリ、読めないディレクトリ、frontmatter が不正な
// スキルはエラーにせずスキップして第 2 戻り値の警告へ載せる。home/skills は
// 利用者やエージェントが書き換える場所のため、1 スキルの問題でセッション
// 全体を落とさない。skills ルート直下のファイルは対象外。
func Load(home string) ([]tool.Tool, []string, error) {
	return loadWith(home, os.ReadDir)
}

// readDirFunc は os.ReadDir と同じシグネチャ。テストが失敗を差し込むためのシーム。
type readDirFunc func(name string) ([]os.DirEntry, error)

func loadWith(home string, readDir readDirFunc) ([]tool.Tool, []string, error) {
	if strings.TrimSpace(home) == "" {
		return nil, nil, errors.New("home が空です")
	}
	root := filepath.Join(home, DirName)
	entries, err := readDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("スキルディレクトリの読み込みに失敗しました: %s: %w", root, err)
	}
	var warnings []string
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	slices.Sort(dirs)

	items := make([]tool.Tool, 0, len(dirs))
	seen := make(map[string]string) // ツール名 → 元ファイルのパス
	for _, dir := range dirs {
		dirPath := filepath.Join(root, dir)
		path, found, err := findSkillFile(dirPath, readDir)
		if err != nil {
			// 読めないディレクトリはスキップする。全セッションを落とさないため（縮退動作）。
			warnings = append(warnings, fmt.Sprintf("スキルディレクトリを読み込めませんでした: %s: %v", dirPath, err))
			continue
		}
		if !found {
			warnings = append(warnings, fmt.Sprintf("SKILL.md が見つかりませんでした: %s", dirPath))
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("スキルを読み込めませんでした: %s: %v", path, err))
			continue
		}
		meta, _, err := parseSkill(data, dir)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("スキル定義が不正なためスキップしました: %s: %v", path, err))
			continue
		}
		name := toolName(meta.Name)
		if prev, exists := seen[name]; exists {
			warnings = append(warnings, fmt.Sprintf(
				"スキルのツール名が衝突したためスキップしました: %s は %s と同じ名前になります", path, prev))
			continue
		}
		seen[name] = path
		items = append(items, NewTool(meta, path))
	}
	return items, warnings, nil
}

// findSkillFile は dirPath 直下で SKILL.md（大文字小文字は区別しない）を探す。
func findSkillFile(dirPath string, readDir readDirFunc) (string, bool, error) {
	files, err := readDir(dirPath)
	if err != nil {
		return "", false, err
	}
	for _, file := range files {
		if !file.IsDir() && strings.EqualFold(file.Name(), SkillFileName) {
			return filepath.Join(dirPath, file.Name()), true, nil
		}
	}
	return "", false, nil
}

// frontmatter は SKILL.md の YAML frontmatter のうち必須項目。
// 規格の任意項目（license / compatibility / metadata / allowed-tools 等）は
// 読み捨てる。
type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// parseSkill は SKILL.md の frontmatter を検証して本文を返す。
// dir はスキルディレクトリ名で、frontmatter の name との一致を検証する。
func parseSkill(data []byte, dir string) (frontmatter, string, error) {
	s := strings.TrimPrefix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\ufeff")
	lines := strings.Split(s, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return frontmatter{}, "", errors.New("SKILL.md の先頭に YAML frontmatter（---）がありません")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return frontmatter{}, "", errors.New("YAML frontmatter の終了（---）がありません")
	}
	var meta frontmatter
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:end], "\n")), &meta); err != nil {
		return frontmatter{}, "", fmt.Errorf("YAML frontmatter の解析に失敗しました: %w", err)
	}
	meta.Name = strings.TrimSpace(meta.Name)
	meta.Description = strings.TrimSpace(meta.Description)
	if err := validateSkillName(meta.Name, dir); err != nil {
		return frontmatter{}, "", err
	}
	if meta.Description == "" {
		return frontmatter{}, "", errors.New("description が空です")
	}
	if utf8.RuneCountInString(meta.Description) > maxDescriptionLength {
		return frontmatter{}, "", fmt.Errorf("description が %d 文字を超えています", maxDescriptionLength)
	}
	body := strings.TrimSpace(strings.Join(lines[end+1:], "\n"))
	return meta, body, nil
}

// validateSkillName は Agent Skills 規格の name 制約とディレクトリ名との一致を検証する。
func validateSkillName(name, dir string) error {
	if name == "" {
		return errors.New("name が空です")
	}
	if utf8.RuneCountInString(name) > maxSkillNameLength {
		return fmt.Errorf("name が %d 文字を超えています: %q", maxSkillNameLength, name)
	}
	if name != dir {
		return fmt.Errorf("name %q がディレクトリ名 %q と一致しません", name, dir)
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		return fmt.Errorf("name はハイフンで始まる・終わることはできません: %q", name)
	}
	if strings.Contains(name, "--") {
		return fmt.Errorf("name に連続するハイフンは使えません: %q", name)
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("name に使えない文字があります: %q", name)
		}
	}
	return nil
}

// toolName はスキル名からツール名を作る。
//
// スキル名は検証済みのため安全な文字しか含まない。OpenAI 互換 API の名前上限
// （64 文字）を超えたら先頭 + "-" + sha256 の先頭 8 文字へ詰める
// （internal/mcp/name.go と同じ規則。name 自体は最大 64 文字のため）。
func toolName(skillName string) string {
	full := ToolNamePrefix + skillName
	if len(full) <= maxToolNameLength {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	keep := maxToolNameLength - hashSuffixLength - 1
	return full[:keep] + "-" + hex.EncodeToString(sum[:])[:hashSuffixLength]
}

// Tool は 1 つのスキル（SKILL.md）を返すツール。
type Tool struct {
	definition tool.Definition
	path       string
	dir        string
}

var _ tool.Tool = (*Tool)(nil)

// NewTool は検証済みの frontmatter と SKILL.md のパスからツールを作る。
//
// description は frontmatter の description を使う。tool_search の結果に載るため、
// 何をするスキルか・いつ使うかが書かれているものを前提とする（規格の必須項目）。
func NewTool(meta frontmatter, path string) *Tool {
	description := fmt.Sprintf("%s Read the skill document at %s.", meta.Description, path)
	return &Tool{
		definition: tool.Definition{
			Name:        toolName(meta.Name),
			Description: description,
			Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		path: path,
		dir:  filepath.Dir(path),
	}
}

// Definition はツール定義を返す。
func (t *Tool) Definition() tool.Definition { return t.definition }

// Execute は frontmatter を除いた SKILL.md の本文を返す。読めなければ失敗結果にする。
func (t *Tool) Execute(ctx context.Context, args json.RawMessage, exec tool.ExecContext) (tool.Outcome, error) {
	data, err := os.ReadFile(t.path)
	if err != nil {
		return tool.Fail("%s: スキルの読み込みに失敗しました: %v", t.definition.Name, err)
	}
	_, body, err := parseSkill(data, filepath.Base(t.dir))
	if err != nil {
		return tool.Fail("%s: スキル本文の解析に失敗しました: %v", t.definition.Name, err)
	}
	return tool.Outcome{Text: body}, nil
}
