package tool_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"
)

// TestDefinitionsAreEnglishAndRequestUserLanguage はツール定義の説明が英語で、
// description 引数を利用者の言語で書くよう指示していることを確認する（§4.4）。
func TestDefinitionsAreEnglishAndRequestUserLanguage(t *testing.T) {
	t.Parallel()
	registry := newRegistry(t)

	for _, definition := range registry.Definitions() {
		if strings.TrimSpace(definition.Description) == "" {
			t.Fatalf("%s の説明が空です", definition.Name)
		}
		if !isASCII(definition.Description) {
			t.Errorf("%s の説明は英語にしてください: %s", definition.Name, definition.Description)
		}
		if !json.Valid(definition.Parameters) {
			t.Errorf("%s の引数スキーマが JSON ではありません: %s", definition.Name, definition.Parameters)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
			t.Fatalf("%s の引数スキーマを解析できません: %v", definition.Name, err)
		}
		for property, field := range schema.Properties {
			if !isASCII(field.Description) {
				t.Errorf("%s.%s の引数説明は英語にしてください: %s",
					definition.Name, property, field.Description)
			}
		}
	}

	var bashSchema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	bash := registry.Definitions()[0]
	if bash.Name != "bash" {
		t.Fatalf("先頭のツール = %q, want bash", bash.Name)
	}
	if err := json.Unmarshal(bash.Parameters, &bashSchema); err != nil {
		t.Fatalf("bash の引数スキーマを解析できません: %v", err)
	}
	if !strings.Contains(bashSchema.Properties["description"].Description, "user's language") {
		t.Fatalf("bash の description 引数が利用者の言語指定を含みません: %s",
			bashSchema.Properties["description"].Description)
	}
}

// isASCII は ASCII 印字可能文字と空白だけで構成されるかを返す。
func isASCII(text string) bool {
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r > unicode.MaxASCII || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// TestDescriptionsSteerEditingToEditAndWrite は、bash の説明がファイル編集を
// edit / write へ誘導していることを固定する。
//
// bash の説明に "fix code" と書いていたため、モデルが sed -i や cat > で編集を
// 済ませ、edit / write が一度も選ばれなかった（実セッションで bash 56 回・
// edit 0 回）。説明文の役割分担が崩れると再発する。
func TestDescriptionsSteerEditingToEditAndWrite(t *testing.T) {
	t.Parallel()
	descriptions := map[string]string{}
	for _, definition := range newRegistry(t).Definitions() {
		descriptions[definition.Name] = definition.Description
	}

	bash := descriptions["bash"]
	if strings.Contains(bash, "fix code") {
		t.Errorf("bash の説明がコード修正を促しています: %s", bash)
	}
	if !strings.Contains(bash, "Do not modify files") {
		t.Errorf("bash の説明がファイル編集の禁止を明示していません: %s", bash)
	}
	if !strings.Contains(bash, "`edit`") || !strings.Contains(bash, "`write`") {
		t.Errorf("bash の説明が edit / write へ誘導していません: %s", bash)
	}

	for _, name := range []string{"edit", "write"} {
		if !strings.Contains(descriptions[name], "instead of") {
			t.Errorf("%s の説明が bash の代わりに使うことを示していません: %s",
				name, descriptions[name])
		}
	}
}
