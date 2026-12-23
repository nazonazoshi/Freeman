package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// loadTools は home の config.json を書いて読み込み、tools 節を取り出す。
func loadTools(t *testing.T, body string) (*Config, error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, body, 0o600)
	var buf bytes.Buffer
	return Load(slog.New(slog.NewTextHandler(&buf, nil)))
}

// TestToolsDefaults は tools 未設定時の既定値を固定する（§13.4）。
func TestToolsDefaults(t *testing.T) {
	cfg, err := loadTools(t, `{}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Tools.Search.MaxResults != DefaultToolsSearchMaxResults {
		t.Errorf("tools.search.max_results = %d, want %d",
			cfg.Tools.Search.MaxResults, DefaultToolsSearchMaxResults)
	}
	if cfg.Tools.Search.DetailSchemaMaxChars != DefaultToolsSearchDetailSchemaMaxChars {
		t.Errorf("tools.search.detail_schema_max_chars = %d, want %d",
			cfg.Tools.Search.DetailSchemaMaxChars, DefaultToolsSearchDetailSchemaMaxChars)
	}
	if len(cfg.Tools.Search.AlwaysPublic) != 0 {
		t.Errorf("tools.search.always_public = %v, want 空", cfg.Tools.Search.AlwaysPublic)
	}

	// 明示的な 0 は未設定として既定値を補う（mcp.timeout_ms などと同じ扱い）。
	cfg, err = loadTools(t, `{"tools": {"search": {"max_results": 0}}}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Tools.Search.MaxResults != DefaultToolsSearchMaxResults {
		t.Errorf("max_results = 0 のとき %d になります", cfg.Tools.Search.MaxResults)
	}
}

// TestToolsLoadsSearchConfig は tools 節の値をそのまま読み込むことを確認する。
func TestToolsLoadsSearchConfig(t *testing.T) {
	cfg, err := loadTools(t, `{
	  "tools": {
	    "search": {
	      "max_results": 12,
	      "detail_schema_max_chars": 4000,
	      "always_public": ["mcp__chrome__take_snapshot", "bash"]
	    }
	  }
	}`)
	if err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if cfg.Tools.Search.MaxResults != 12 {
		t.Errorf("tools.search.max_results = %d, want 12", cfg.Tools.Search.MaxResults)
	}
	if cfg.Tools.Search.DetailSchemaMaxChars != 4000 {
		t.Errorf("tools.search.detail_schema_max_chars = %d, want 4000",
			cfg.Tools.Search.DetailSchemaMaxChars)
	}
	want := []string{"mcp__chrome__take_snapshot", "bash"}
	if strings.Join(cfg.Tools.Search.AlwaysPublic, ",") != strings.Join(want, ",") {
		t.Errorf("tools.search.always_public = %v, want %v", cfg.Tools.Search.AlwaysPublic, want)
	}
}

// TestToolsAcceptsBoundaryValues は境界値を受け付けることを確認する（R-TS-10）。
func TestToolsAcceptsBoundaryValues(t *testing.T) {
	longest := strings.Repeat("a", 64)
	body := fmt.Sprintf(`{"tools": {"search": {
	  "max_results": 20,
	  "detail_schema_max_chars": 1,
	  "always_public": ["t1", "t2", "t3", "t4", "t5", "t6", "t7", %q]
	}}}`, longest)
	cfg, err := loadTools(t, body)
	if err != nil {
		t.Fatalf("境界値で Load が失敗しました: %v", err)
	}
	if len(cfg.Tools.Search.AlwaysPublic) != MaxToolsAlwaysPublic {
		t.Errorf("always_public の件数 = %d, want %d",
			len(cfg.Tools.Search.AlwaysPublic), MaxToolsAlwaysPublic)
	}
}

// TestToolsRejectsInvalidValues は R-TS-12 の厳格な検証を固定する。
//
// 不正値は既定値へ落とさず起動エラーにする。
func TestToolsRejectsInvalidValues(t *testing.T) {
	alwaysNine := `{"tools": {"search": {"always_public": [` +
		`"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"]}}}`
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "max_results の下限", body: `{"tools": {"search": {"max_results": -1}}}`, want: "max_results"},
		{name: "max_results の上限", body: `{"tools": {"search": {"max_results": 21}}}`, want: "max_results"},
		{
			name: "detail_schema_max_chars",
			body: `{"tools": {"search": {"detail_schema_max_chars": -1}}}`,
			want: "detail_schema_max_chars",
		},
		{name: "always_public の件数", body: alwaysNine, want: "always_public"},
		{
			name: "always_public の重複",
			body: `{"tools": {"search": {"always_public": ["bash", "bash"]}}}`,
			want: "重複",
		},
		{
			name: "always_public の空白",
			body: `{"tools": {"search": {"always_public": ["bad name"]}}}`,
			want: "always_public",
		},
		{
			name: "always_public の長さ",
			body: `{"tools": {"search": {"always_public": ["` + strings.Repeat("a", 65) + `"]}}}`,
			want: "always_public",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := loadTools(t, tt.body); err == nil {
				t.Fatalf("%s で Load が成功しました", tt.name)
			} else if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("エラーに %q が含まれていません: %s", tt.want, err)
			}
		})
	}
}
