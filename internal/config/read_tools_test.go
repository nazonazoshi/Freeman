package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"freeman/internal/config"
)

// TestReadTools は /options の表示用に現在の tools 節だけを読むことを確認する（R-TS-16）。
func TestReadTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), config.ConfigFileName)
	body := `{"tools": {"search": {"always_public": ["mcp__docs__search_code"]}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("config.json の書き込みに失敗しました: %v", err)
	}
	tools, err := config.ReadTools(path)
	if err != nil {
		t.Fatalf("ReadTools が失敗しました: %v", err)
	}
	// 未設定の値は起動時と同じ既定値で補う。
	if tools.Search.MaxResults != config.DefaultToolsSearchMaxResults {
		t.Errorf("max_results = %d, want %d", tools.Search.MaxResults, config.DefaultToolsSearchMaxResults)
	}
	if tools.Search.DetailSchemaMaxChars != config.DefaultToolsSearchDetailSchemaMaxChars {
		t.Errorf("detail_schema_max_chars = %d", tools.Search.DetailSchemaMaxChars)
	}
	if len(tools.Search.AlwaysPublic) != 1 {
		t.Errorf("always_public = %v", tools.Search.AlwaysPublic)
	}

	// tools 節が無ければ既定値を返す。
	empty := filepath.Join(t.TempDir(), config.ConfigFileName)
	if err := os.WriteFile(empty, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("config.json の書き込みに失敗しました: %v", err)
	}
	tools, err = config.ReadTools(empty)
	if err != nil {
		t.Fatalf("ReadTools が失敗しました: %v", err)
	}
	if tools.Search.MaxResults != config.DefaultToolsSearchMaxResults {
		t.Errorf("max_results = %d, want %d", tools.Search.MaxResults, config.DefaultToolsSearchMaxResults)
	}
	if tools.Search.DetailSchemaMaxChars != config.DefaultToolsSearchDetailSchemaMaxChars {
		t.Errorf("detail_schema_max_chars = %d", tools.Search.DetailSchemaMaxChars)
	}
	if len(tools.Search.AlwaysPublic) != 0 {
		t.Errorf("always_public = %v, want 空", tools.Search.AlwaysPublic)
	}
}
