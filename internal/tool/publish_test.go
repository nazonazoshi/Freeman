package tool_test

import (
	"slices"
	"testing"

	"freeman/internal/tool"
)

// definitionNames は定義の名前を並び順のまま返す。
func definitionNames(definitions []tool.Definition) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

// TestRegistryDefinitionsWithoutPublish は A-TS-17 の契約を確認する。
//
// Publish を呼ばなければ全件公開で、定義は登録順に並ぶ（索引専用レジストリの挙動）。
func TestRegistryDefinitionsWithoutPublish(t *testing.T) {
	registry := newRegistry(t)
	want := []string{"bash", "edit", "write"}
	if got := definitionNames(registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}

	// 空の Publish も全件公開に戻す。
	if err := registry.Publish(nil); err != nil {
		t.Fatalf("Publish(nil) が失敗しました: %v", err)
	}
	if got := definitionNames(registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Publish(nil) 後の Definitions() = %v, want %v", got, want)
	}
	if err := registry.Publish([]string{}); err != nil {
		t.Fatalf("Publish(空) が失敗しました: %v", err)
	}
	if got := definitionNames(registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Publish(空) 後の Definitions() = %v, want %v", got, want)
	}
}

// TestRegistryPublishKeepsRegistrationOrder は公開しても並びが登録順のままであることを確認する。
func TestRegistryPublishKeepsRegistrationOrder(t *testing.T) {
	registry := newRegistry(t)
	// 引数の順（write → bash）ではなく登録順（bash → write）で返す。
	if err := registry.Publish([]string{"write", "bash"}); err != nil {
		t.Fatalf("Publish が失敗しました: %v", err)
	}
	want := []string{"bash", "write"}
	if got := definitionNames(registry.Definitions()); !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}
	// All は公開設定に依らず全登録を返す。
	if got, want := definitionNames(registry.All()), []string{"bash", "edit", "write"}; !slices.Equal(got, want) {
		t.Fatalf("All() = %v, want %v", got, want)
	}
	if got, want := registry.Names(), []string{"bash", "edit", "write"}; !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

// TestRegistryPublishRejectsUnknownAndDuplicate は公開名の誤りを拒否することを確認する。
func TestRegistryPublishRejectsUnknownAndDuplicate(t *testing.T) {
	registry := newRegistry(t)
	if err := registry.Publish([]string{"bash", "fetchurl"}); err == nil {
		t.Fatal("未登録のツール名が拒否されていません")
	}
	if err := registry.Publish([]string{"bash", "bash"}); err == nil {
		t.Fatal("重複したツール名が拒否されていません")
	}
	// エラーのときは公開集合を変えない（直前の全件公開のまま）。
	if got, want := definitionNames(registry.Definitions()), []string{"bash", "edit", "write"}; !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}
}

// TestRegistryLookup は名前からの解決を確認する。
func TestRegistryLookup(t *testing.T) {
	registry := newRegistry(t)
	item, ok := registry.Lookup("edit")
	if !ok {
		t.Fatal("登録済みのツールが見つかりません")
	}
	if got := item.Definition().Name; got != "edit" {
		t.Errorf("Definition().Name = %q, want edit", got)
	}
	if item, ok := registry.Lookup("fetchurl"); ok || item != nil {
		t.Errorf("未登録のツールが返りました: %v", item)
	}
	// 公開しなくても実行できる（登録と公開は別）。
	if err := registry.Publish([]string{"bash"}); err != nil {
		t.Fatalf("Publish が失敗しました: %v", err)
	}
	if _, ok := registry.Lookup("edit"); !ok {
		t.Error("非公開にしたツールが解決できません")
	}
}
