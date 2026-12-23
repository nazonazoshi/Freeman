package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// outputsDirName はセッションディレクトリ内の全文保存先。
const outputsDirName = "outputs"

// maxOutputNameSuffix は全文ファイル名の連番上限。
const maxOutputNameSuffix = 100

// Registry は登録済みツールを名前で引く。定義の並びは登録順で固定する。
//
// 登録（実行できる全ツール）と公開（API の tools 配列に載せるツール）を分ける（§13.2.2）。
// Publish を呼ばなければ全件公開（索引専用のレジストリで使う）。
type Registry struct {
	tools map[string]Tool
	order []string
	// published は公開するツール名の集合。nil なら全件公開。
	published map[string]struct{}
	// invokeOnly は tool_invoke 経由でのみ実行できるツール名の集合。
	invokeOnly map[string]struct{}
}

// NewRegistry はツールを登録する。名前の重複・空の名前はエラー。
func NewRegistry(tools ...Tool) (*Registry, error) {
	registry := &Registry{tools: make(map[string]Tool, len(tools))}
	for _, item := range tools {
		if item == nil {
			return nil, fmt.Errorf("ツールが nil です")
		}
		name := item.Definition().Name
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("ツール名が空です")
		}
		if _, exists := registry.tools[name]; exists {
			return nil, fmt.Errorf("ツール名が重複しています: %s", name)
		}
		registry.tools[name] = item
		registry.order = append(registry.order, name)
	}
	return registry, nil
}

// Publish は API の tools 配列へ載せるツール名を確定する（§13.8.4）。
//
// 空なら全件公開。未知の名前と重複はエラーにし、公開集合は変えない。
// 定義の並びは登録順で、引数の順ではない（§13.3.4 の並びを固定するため）。
func (r *Registry) Publish(names []string) error {
	if len(names) == 0 {
		r.published = nil
		return nil
	}
	published := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := r.tools[name]; !ok {
			return fmt.Errorf("未登録のツール名です: %s", name)
		}
		if _, ok := published[name]; ok {
			return fmt.Errorf("ツール名が重複しています: %s", name)
		}
		published[name] = struct{}{}
	}
	r.published = published
	return nil
}

// MarkInvokeOnly は指定ツールを tool_invoke 経由でのみ実行できるようにする。
// 直接の Registry.Execute は拒否するが、Definitions()/Lookup() は通常どおり返す。
func (r *Registry) MarkInvokeOnly(names ...string) error {
	if r.invokeOnly == nil {
		r.invokeOnly = make(map[string]struct{})
	}
	for _, name := range names {
		if _, ok := r.tools[name]; !ok {
			return fmt.Errorf("未登録のツール名です: %s", name)
		}
		r.invokeOnly[name] = struct{}{}
	}
	return nil
}

// IsInvokeOnly はツールが invoke-only かを返す。
func (r *Registry) IsInvokeOnly(name string) bool {
	if r == nil {
		return false
	}
	_, ok := r.invokeOnly[name]
	return ok
}

// IsPublished はツールが明示的な公開集合（API の tools 配列）に入っているかを返す。
// Publish を呼ばないレジストリは公開集合を持たないため false を返す
// （単体利用の検索・invoke を壊さないため。Build は公開集合を明示的に張る）。
func (r *Registry) IsPublished(name string) bool {
	if r == nil || r.published == nil {
		return false
	}
	_, ok := r.published[name]
	return ok
}

// IsInvocable は tool_invoke の対象になるかを返す。
// 公開済みツールとメタ 2（tool_search / tool_invoke）は対象外
// （公開済みは直接呼べるため invoke 経由にする必要がない。R-TS-6a）。
func (r *Registry) IsInvocable(name string) bool {
	if r == nil || name == searchName || name == invokeName {
		return false
	}
	if _, ok := r.tools[name]; !ok {
		return false
	}
	return !r.IsPublished(name)
}

// Definitions は公開するツールの定義を登録順で返す。Publish を呼ばなければ全件。
func (r *Registry) Definitions() []Definition {
	if r == nil {
		return nil
	}
	definitions := make([]Definition, 0, len(r.order))
	for _, name := range r.order {
		if r.published != nil {
			if _, ok := r.published[name]; !ok {
				continue
			}
		}
		definitions = append(definitions, r.tools[name].Definition())
	}
	return definitions
}

// All は登録順の全ツール定義を返す。公開設定に依らない（索引構築とテストで使う）。
func (r *Registry) All() []Definition {
	if r == nil {
		return nil
	}
	definitions := make([]Definition, 0, len(r.order))
	for _, name := range r.order {
		definitions = append(definitions, r.tools[name].Definition())
	}
	return definitions
}

// Lookup は名前からツールを引く。tool_invoke が使う。
func (r *Registry) Lookup(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	item, ok := r.tools[name]
	return item, ok
}

// Origin はツールの提供元を返す。OriginProvider を実装しないツールはゼロ値。
func (r *Registry) Origin(name string) Origin {
	if r == nil {
		return Origin{}
	}
	item, ok := r.tools[name]
	if !ok {
		return Origin{}
	}
	provider, ok := item.(OriginProvider)
	if !ok {
		return Origin{}
	}
	return provider.Origin()
}

// Names は登録順のツール名を返す。公開設定に依らず全登録を返す。
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.order...)
}

// Execute はツールを 1 回実行し、§7 の規則で切り詰めて返す。
//
// 未知のツール名・引数の JSON 不正は失敗結果にする。全文は上限を超えたときだけ
// sessions/<id>/outputs/<turn>-<seq>-<tool>.txt へ保存する（R-TOL-10 / R-OUT-1）。
func (r *Registry) Execute(ctx context.Context, name, arguments string, exec ExecContext) (Result, error) {
	item, ok := r.tools[name]
	if !ok {
		return Result{Text: fmt.Sprintf("ERROR: unknown tool: %s", name), Failed: true}, nil
	}
	if _, restricted := r.invokeOnly[name]; restricted && !exec.ViaInvoke {
		return Result{
			Text:   fmt.Sprintf("ERROR: %s must be invoked via tool_invoke", name),
			Failed: true,
		}, nil
	}
	raw := json.RawMessage(strings.TrimSpace(arguments))
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if !json.Valid(raw) {
		return Result{
			Text:   fmt.Sprintf("ERROR: %s: arguments が JSON オブジェクトではありません", name),
			Failed: true,
		}, nil
	}

	outcome, err := item.Execute(ctx, raw, exec)
	if err != nil {
		return Result{}, err
	}

	result := Result{
		Text:           outcome.Text,
		ExitCode:       outcome.ExitCode,
		Failed:         outcome.Failed,
		Target:         outcome.Target,
		Via:            outcome.Via,
		Origin:         outcome.Origin,
		SearchHits:     outcome.SearchHits,
		Truncated:      outcome.Truncated,
		FullOutputPath: outcome.FullOutputPath,
		Images:         outcome.Images,
	}
	if result.Truncated {
		// メタツール経由で内側が既に切り詰めて保存済みなら二重に保存しない。
		return result, nil
	}
	if exec.OutputMaxChars <= 0 || runeLen(result.Text) <= exec.OutputMaxChars {
		return result, nil
	}

	saveName := name
	if result.Target != "" {
		// メタツール経由の実行は対象ツール名で保存する（R-TS-21）。
		saveName = result.Target
	}
	path, saveErr := saveFullOutput(exec, saveName, result.Text)
	if saveErr != nil {
		return Result{}, saveErr
	}
	truncated, _ := Truncate(result.Text, TruncateOptions{
		MaxChars: exec.OutputMaxChars,
		Success:  !outcome.Failed,
		FullPath: path,
	})
	result.Text = truncated
	result.Truncated = true
	result.FullOutputPath = path
	return result, nil
}

// saveFullOutput は切り詰める前の全文を保存し、その絶対パスを返す。
// 同名ファイルが既にあれば連番を足し、既存の全文を上書きしない（A32）。
func saveFullOutput(exec ExecContext, name, text string) (string, error) {
	return saveOutputFile(exec, fmt.Sprintf("%d-%d-%s", exec.Turn, exec.Seq, name), text)
}

// saveOutputFile は base.txt へ全文を保存し、その絶対パスを返す。
// 同名ファイルが既にあれば連番を足す（A32）。
func saveOutputFile(exec ExecContext, base, text string) (string, error) {
	dir := filepath.Join(exec.SessionDir, outputsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("outputs ディレクトリの作成に失敗しました: %s: %w", dir, err)
	}
	for suffix := 1; suffix <= maxOutputNameSuffix; suffix++ {
		filename := base + ".txt"
		if suffix > 1 {
			filename = fmt.Sprintf("%s-%d.txt", base, suffix)
		}
		path := filepath.Join(dir, filename)
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("全文の保存先を確認できませんでした: %s: %w", path, err)
		}
		if err := writeFileAtomic(path, []byte(text), 0o600); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("全文の保存先を確保できませんでした: %s/%s.txt", dir, base)
}
