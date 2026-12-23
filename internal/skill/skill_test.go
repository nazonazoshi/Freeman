package skill

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"freeman/internal/tool"
)

// deployAndLoad は home へ展開して読み込む共通経路。
func deployAndLoad(t *testing.T, home string) ([]tool.Tool, []string) {
	t.Helper()
	if err := Deploy(home); err != nil {
		t.Fatalf("Deploy が失敗しました: %v", err)
	}
	items, warnings, err := Load(home)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	return items, warnings
}

// skillMD は name / description を持つ最小の SKILL.md 本文を作る。
func skillMD(name, description, body string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
}

func TestDeployAndLoad(t *testing.T) {
	home := t.TempDir()
	items, warnings := deployAndLoad(t, home)
	if len(warnings) != 0 {
		t.Errorf("埋め込みスキルで警告が出ています: %v", warnings)
	}
	if len(items) == 0 {
		t.Fatal("埋め込みスキルが展開・登録されていません")
	}
	names := make(map[string]bool, len(items))
	for _, item := range items {
		names[item.Definition().Name] = true
	}
	if !names["skill_freeman-config-reference"] {
		t.Errorf("freeman-config-reference が登録されていません: %v", names)
	}
	if !names["skill_freeman-api"] {
		t.Errorf("freeman-api が登録されていません: %v", names)
	}
	if !names["skill_freeman-install-skill"] {
		t.Errorf("freeman-install-skill が登録されていません: %v", names)
	}
}

func TestDeployOverwriteManaged(t *testing.T) {
	home := t.TempDir()
	// 埋め込み済みの freeman-* を書き換えたファイルと余分なファイル、埋め込みに無い freeman-* を置く。
	custom := skillMD("freeman-config-reference", "カスタム版の説明", "# カスタム版")
	writeSkillFile(t, home, "freeman-config-reference", SkillFileName, custom)
	writeSkillFile(t, home, "freeman-config-reference", "stale.md", "古い補助ファイル")
	writeSkillFile(t, home, "freeman-obsolete", SkillFileName, skillMD("freeman-obsolete", "廃止", "# 廃止"))
	if err := os.WriteFile(filepath.Join(home, DirName, "freeman-stray.txt"), []byte("ゴミ"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 利用者の非 freeman-* スキルは残ること。
	writeSkill(t, home, "my-custom", skillMD("my-custom", "利用者スキル", "# 利用者"))

	items, _ := deployAndLoad(t, home)
	found := false
	for _, item := range items {
		if item.Definition().Name != "skill_freeman-config-reference" {
			continue
		}
		found = true
		outcome, err := item.Execute(context.Background(), json.RawMessage("{}"), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if !strings.Contains(outcome.Text, "config.json") || outcome.Text == "# カスタム版" {
			t.Errorf("freeman-* が上書きされていません: %.200s", outcome.Text)
		}
	}
	if !found {
		t.Fatal("skill_freeman-config-reference が登録されていません")
	}
	for _, removed := range []string{
		filepath.Join(home, DirName, "freeman-config-reference", "stale.md"),
		filepath.Join(home, DirName, "freeman-obsolete"),
		filepath.Join(home, DirName, "freeman-stray.txt"),
	} {
		if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("管理対象外・古いファイルが残っています: %s (err=%v)", removed, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, DirName, "my-custom", SkillFileName)); err != nil {
		t.Errorf("非 freeman-* の利用者スキルが消えています: %v", err)
	}
}

func TestDeployDoesNotOverwriteUnmanaged(t *testing.T) {
	home := t.TempDir()
	// 先に自前の SKILL.md を置いてから deployFrom で展開する。非 freeman-* は残ること。
	writeSkill(t, home, "custom-tool", skillMD("custom-tool", "カスタム版", "# カスタム版"))
	writeSkill(t, home, "freeman-demo", skillMD("freeman-demo", "古い版", "# 古い版"))

	fsys := fstest.MapFS{
		"docs/custom-tool/SKILL.md":  &fstest.MapFile{Data: []byte(skillMD("custom-tool", "埋め込み版", "# 埋め込み版"))},
		"docs/freeman-demo/SKILL.md": &fstest.MapFile{Data: []byte(skillMD("freeman-demo", "新版", "# 新版"))},
	}
	if err := deployFrom(fsys, "docs", home); err != nil {
		t.Fatalf("deployFrom が失敗しました: %v", err)
	}
	gotUnmanaged, err := os.ReadFile(filepath.Join(home, DirName, "custom-tool", SkillFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotUnmanaged), "# カスタム版") {
		t.Errorf("非 freeman-* の既存ファイルが上書きされました: %q", string(gotUnmanaged))
	}
	gotManaged, err := os.ReadFile(filepath.Join(home, DirName, "freeman-demo", SkillFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotManaged), "# 新版") {
		t.Errorf("freeman-* が上書きされていません: %q", string(gotManaged))
	}
}

func TestExecuteReturnsBody(t *testing.T) {
	home := t.TempDir()
	items, _ := deployAndLoad(t, home)
	found := false
	for _, item := range items {
		if item.Definition().Name != "skill_freeman-config-reference" {
			continue
		}
		found = true
		outcome, err := item.Execute(context.Background(), json.RawMessage("{}"), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if outcome.Failed {
			t.Fatalf("スキルの読み込みに失敗しました: %s", outcome.Text)
		}
		if !strings.Contains(outcome.Text, "config.json") {
			t.Errorf("スキル本文に config.json の説明がありません")
		}
		if strings.Contains(outcome.Text, "name: freeman-config-reference") {
			t.Errorf("スキル本文に frontmatter が含まれています")
		}
	}
	if !found {
		t.Fatal("skill_freeman-config-reference が登録されていません")
	}
}

func TestLoadMissingDir(t *testing.T) {
	items, _, err := Load(filepath.Join(t.TempDir(), "empty"))
	if err != nil {
		t.Fatalf("存在しないディレクトリはエラーにしない: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("存在しないディレクトリからツールが登録されました: %d", len(items))
	}
}

// writeSkill は home/skills/<dir>/SKILL.md へ本文を書く。
func writeSkill(t *testing.T, home, dir, body string) {
	t.Helper()
	writeSkillFile(t, home, dir, SkillFileName, body)
}

func writeSkillFile(t *testing.T, home, dir, file, body string) {
	t.Helper()
	d := filepath.Join(home, DirName, dir)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadWithoutSkillFile(t *testing.T) {
	home := t.TempDir()
	writeSkillFile(t, home, "no-skill", "memo.md", "# SKILL.md ではない")
	writeSkill(t, home, "ok-skill", skillMD("ok-skill", "読めるスキル", "# 読める側"))
	items, warnings, err := Load(home)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(items) != 1 || items[0].Definition().Name != "skill_ok-skill" {
		t.Fatalf("SKILL.md のあるスキルだけ登録する想定です: %v", items)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "SKILL.md") {
		t.Errorf("SKILL.md が無いディレクトリの警告が出ていません: %v", warnings)
	}
}

func TestLoadInvalidFrontmatterSkipped(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		{"frontmatterなし", "no-frontmatter", "# 見出しだけ"},
		{"nameとディレクトリが不一致", "some-skill", skillMD("other-name", "説明", "# 本文")},
		{"大文字を含むname", "Upper-skill", skillMD("Upper-skill", "説明", "# 本文")},
		{"ハイフン始まりのname", "-bad", skillMD("-bad", "説明", "# 本文")},
		{"連続ハイフンのname", "a--b", skillMD("a--b", "説明", "# 本文")},
		{"descriptionが空", "no-desc", skillMD("no-desc", "", "# 本文")},
		{"nameが空", "no-name", "---\ndescription: 説明\n---\n\n# 本文\n"},
		{"frontmatterが閉じていない", "unclosed", "---\nname: unclosed\ndescription: 説明\n\n# 本文\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeSkill(t, home, tc.dir, tc.body)
			items, warnings, err := Load(home)
			if err != nil {
				t.Fatalf("不正なスキルでも Load はエラーにしない: %v", err)
			}
			if len(items) != 0 {
				t.Fatalf("不正なスキルが登録されました: %v", items)
			}
			if len(warnings) != 1 {
				t.Errorf("スキップの警告が 1 件出る想定です: %v", warnings)
			}
		})
	}
}

func TestLoadLowercaseSkillFile(t *testing.T) {
	home := t.TempDir()
	// ファイル名の大文字小文字は区別しないこと（Windows の case 差異を吸収）。
	writeSkillFile(t, home, "lower-skill", "skill.md", skillMD("lower-skill", "小文字ファイル名のスキル", "# 本文"))
	items, warnings, err := Load(home)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("警告は出ない想定です: %v", warnings)
	}
	if len(items) != 1 || items[0].Definition().Name != "skill_lower-skill" {
		t.Fatalf("skill.md が読めていません: %d", len(items))
	}
}

func TestLoadRootFileIgnored(t *testing.T) {
	home := t.TempDir()
	// skills ルート直下のファイルはスキルディレクトリではないため無視されること。
	root := filepath.Join(home, DirName)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, SkillFileName), []byte(skillMD("loose", "説明", "# ルート直下")), 0o644); err != nil {
		t.Fatal(err)
	}
	items, warnings, err := Load(home)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("ルート直下のファイルは登録しません: %d", len(items))
	}
	if len(warnings) != 0 {
		t.Errorf("ルート直下は警告にも載せません: %v", warnings)
	}
}

func TestLoadUnreadableDirSkipped(t *testing.T) {
	home := t.TempDir()
	writeSkill(t, home, "ok-skill", skillMD("ok-skill", "読める側", "# 読める側"))
	writeSkill(t, home, "broken", skillMD("broken", "読めない側", "# 読めない側"))
	// OS の権限操作は環境差異が大きいため、readDir のシームで失敗を差し込む。
	items, warnings, err := loadWith(home, func(name string) ([]os.DirEntry, error) {
		if filepath.Base(name) == "broken" {
			return nil, errors.New("access denied")
		}
		return os.ReadDir(name)
	})
	if err != nil {
		t.Fatalf("読めないディレクトリはエラーにしない: %v", err)
	}
	if len(items) != 1 {
		t.Errorf("読める側だけ登録する想定です: %d", len(items))
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "broken") {
		t.Errorf("読めないディレクトリの警告が出ていません: %v", warnings)
	}
}

func TestParseSkill(t *testing.T) {
	body := skillMD("pdf-processing", "Extract PDF text. Use when handling PDFs.", "# PDF 処理")
	// 規格の任意項目（license / metadata 等）があっても読めること。
	body = strings.Replace(body, "description: Extract PDF text. Use when handling PDFs.",
		"description: Extract PDF text. Use when handling PDFs.\nlicense: Apache-2.0\nmetadata:\n  author: example", 1)
	meta, text, err := parseSkill([]byte(body), "pdf-processing")
	if err != nil {
		t.Fatalf("parseSkill が失敗しました: %v", err)
	}
	if meta.Name != "pdf-processing" {
		t.Errorf("name = %q, want pdf-processing", meta.Name)
	}
	if !strings.Contains(meta.Description, "Extract PDF text") {
		t.Errorf("description = %q", meta.Description)
	}
	if text != "# PDF 処理" {
		t.Errorf("本文 = %q, want %q（前後の空白は除く）", text, "# PDF 処理")
	}
}

func TestToolNameLong(t *testing.T) {
	// 64 文字のスキル名はツール名（prefix 付きで 70 文字）を 64 文字に詰めること。
	got := toolName(strings.Repeat("a", 64))
	if len(got) != maxToolNameLength {
		t.Errorf("長い名前は 64 文字に詰める: got %d (%q)", len(got), got)
	}
	if !strings.Contains(got, "-") {
		t.Errorf("ハッシュ suffix の区切りがありません: %s", got)
	}
	// 同じ接頭辞でも異なるスキル名は異なるツール名になること。
	a := toolName(strings.Repeat("a", 63) + "1")
	b := toolName(strings.Repeat("a", 63) + "2")
	if a == b {
		t.Errorf("ハッシュ衝突しています: %q", a)
	}
}

func TestToolNameShort(t *testing.T) {
	if got := toolName("freeman-config-reference"); got != "skill_freeman-config-reference" {
		t.Errorf("toolName = %q, want skill_freeman-config-reference", got)
	}
}
