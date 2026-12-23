package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// countingReader は ReadAt の読み出し位置と量を記録する。
type countingReader struct {
	reader *bytes.Reader
	read   int64
	// from は最も手前の読み出し位置。
	from int64
}

// newCountingReader は記録付きの読み取り元を作る。
func newCountingReader(data []byte) *countingReader {
	return &countingReader{reader: bytes.NewReader(data), from: int64(len(data))}
}

// ReadAt は読み出しを記録してから元の読み取り元へ委譲する。
func (r *countingReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := r.reader.ReadAt(p, offset)
	r.read += int64(n)
	if offset < r.from {
		r.from = offset
	}
	return n, err
}

// traceFiller は model 行ではないトレース行を size バイト分並べたものを返す。
func traceFiller(size int) string {
	line := `{"type":"tool","turn_id":"turn-1","full_output":"` +
		strings.Repeat("x", 900) + `"}` + "\n"
	return strings.Repeat(line, size/len(line)+1)
}

// modelTraceLine は prefix_sha256 を持つ model 行を返す。
func modelTraceLine(hash string) string {
	return `{"type":"model","turn_id":"turn-1","prefix_sha256":"` + hash + `"}` + "\n"
}

// TestLastPrefixHashTailReadsOnlyTail は、最後のモデル呼び出し行が末尾の 1 チャンクに
// あるとき、先行行を読まずに済むことを固定する。
func TestLastPrefixHashTailReadsOnlyTail(t *testing.T) {
	const modelHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	data := []byte(traceFiller(2<<20) + modelTraceLine(modelHash))
	reader := newCountingReader(data)

	if got := lastPrefixHashTail(reader, int64(len(data))); got != modelHash {
		t.Fatalf("prefix_sha256 = %q, want %q", got, modelHash)
	}
	if reader.read > traceTailChunk {
		t.Errorf("読み出し量 = %d バイト, want %d バイト以下", reader.read, traceTailChunk)
	}
	if reader.from < int64(len(data))-traceTailChunk {
		t.Errorf("読み出し開始位置 = %d, want %d 以降", reader.from, int64(len(data))-traceTailChunk)
	}
}

// TestLastPrefixHashTailWidensWindow は、最後のモデル呼び出し行が 1 チャンクに収まらない
// 位置にあるとき、チャンクを広げて見つけることを固定する。
func TestLastPrefixHashTailWidensWindow(t *testing.T) {
	const modelHash = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	// モデル行を末尾から 2 チャンク弱手前に置き、境界をまたがせる。
	data := []byte(traceFiller(2<<20) + modelTraceLine(modelHash) + traceFiller(traceTailChunk*3/2))
	reader := newCountingReader(data)

	if got := lastPrefixHashTail(reader, int64(len(data))); got != modelHash {
		t.Fatalf("prefix_sha256 = %q, want %q", got, modelHash)
	}
	if reader.read > traceTailChunk*3 {
		t.Errorf("読み出し量 = %d バイト, want %d バイト以下", reader.read, traceTailChunk*3)
	}
}

// TestLastPrefixHashTailGivesUpBeyondLimit は、上限より手前にしかモデル呼び出し行が無い
// ときに、全行を読まずに空を返すことを固定する。
func TestLastPrefixHashTailGivesUpBeyondLimit(t *testing.T) {
	const modelHash = "aaaaaaaabbbbbbbbccccccccddddddddeeeeeeeeffffffff0000000011111111"
	data := []byte(modelTraceLine(modelHash) + traceFiller(traceTailLimit*3))
	reader := newCountingReader(data)

	if got := lastPrefixHashTail(reader, int64(len(data))); got != "" {
		t.Fatalf("prefix_sha256 = %q, want 空", got)
	}
	if reader.read > traceTailLimit {
		t.Errorf("読み出し量 = %d バイト, want %d バイト以下", reader.read, traceTailLimit)
	}
}

// TestLastTracePrefixHashHandlesFiles は実ファイルの境界（空・該当行なし・改行なし）を
// 固定する。
func TestLastTracePrefixHashHandlesFiles(t *testing.T) {
	dir := t.TempDir()
	if got := lastTracePrefixHash(filepath.Join(dir, "missing.jsonl")); got != "" {
		t.Errorf("存在しないトレース = %q, want 空", got)
	}

	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatalf("空ファイルの作成に失敗しました: %v", err)
	}
	if got := lastTracePrefixHash(empty); got != "" {
		t.Errorf("空のトレース = %q, want 空", got)
	}

	noModel := filepath.Join(dir, "tool-only.jsonl")
	if err := os.WriteFile(noModel, []byte(traceFiller(4096)), 0o600); err != nil {
		t.Fatalf("トレースの作成に失敗しました: %v", err)
	}
	if got := lastTracePrefixHash(noModel); got != "" {
		t.Errorf("モデル行の無いトレース = %q, want 空", got)
	}

	// 末尾に改行が無くても最後の行を読む。
	noNewline := filepath.Join(dir, "no-newline.jsonl")
	const modelHash = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	body := strings.TrimSuffix(modelTraceLine(modelHash), "\n")
	if err := os.WriteFile(noNewline, []byte(body), 0o600); err != nil {
		t.Fatalf("トレースの作成に失敗しました: %v", err)
	}
	if got := lastTracePrefixHash(noNewline); got != modelHash {
		t.Errorf("改行なしのトレース = %q, want %q", got, modelHash)
	}
}
