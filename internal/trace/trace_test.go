package trace_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/testutil"
	"freeman/internal/trace"
)

// modelLine はテストで追記するモデル呼び出しの行。
type modelLine struct {
	Type  string `json:"type"`
	Model string `json:"model"`
}

// readLines は trace.jsonl を行ごとに分けて返す。
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("トレースを読めませんでした: %v", err)
	}
	trimmed := strings.TrimSuffix(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// TestAppendAddsOneJSONLinePerCall は 1 行 1 JSON で追記されることを固定する（R-TRC-1）。
func TestAppendAddsOneJSONLinePerCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), trace.FileName)

	first := modelLine{Type: trace.TypeModel, Model: "model-a"}
	if err := trace.Append(path, first); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}
	second := modelLine{Type: trace.TypeTool, Model: "model-b"}
	if err := trace.Append(path, second); err != nil {
		t.Fatalf("2 回目の Append が失敗しました: %v", err)
	}

	lines := readLines(t, path)
	if len(lines) != 2 {
		t.Fatalf("行数 = %d, want 2: %v", len(lines), lines)
	}
	for index, want := range []modelLine{first, second} {
		var got modelLine
		if err := json.Unmarshal([]byte(lines[index]), &got); err != nil {
			t.Fatalf("%d 行目の JSON が不正です: %v", index+1, err)
		}
		if got != want {
			t.Fatalf("%d 行目 = %+v, want %+v", index+1, got, want)
		}
	}
}

// TestAppendCreatesDirectoryAndFileWithPrivateMode は作成時の権限を固定する。
func TestAppendCreatesDirectoryAndFileWithPrivateMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions", "session-1")
	path := filepath.Join(dir, trace.FileName)

	if err := trace.Append(path, modelLine{Type: trace.TypeRecovery}); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}

	testutil.AssertFileMode(t, dir, 0o700)
	testutil.AssertFileMode(t, path, 0o600)
}

// TestAppendRejectsUnmarshalableLine は JSON にできない行を書かずにエラーを返すことを固定する。
func TestAppendRejectsUnmarshalableLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, trace.FileName)

	err := trace.Append(path, map[string]any{"bad": func() {}})
	if err == nil {
		t.Fatal("JSON 変換の失敗が返りませんでした")
	}
	if !strings.Contains(err.Error(), "トレースの JSON 変換に失敗しました") {
		t.Fatalf("エラー = %v", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("変換に失敗した行のファイルが作られています: %v", statErr)
	}
}
