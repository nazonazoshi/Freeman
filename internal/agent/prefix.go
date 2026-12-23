package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"freeman/internal/provider"
	"freeman/internal/trace"
	"freeman/internal/transcript"
)

// cacheBreakExternalEdit はプレフィックスが変わった理由（R-CCH-5）。
//
// プレフィックスは system・tools・初回ユーザーメッセージだけで、前二者はセッション中に
// 変わらない。したがってハッシュの変化は transcript の外部編集（モデルによる編集を含む）
// か last-good からの復元を意味する。ただし MCP のツール更新（D-MCP-5）とプロファイル
// 切替では tools が変わるため、tools のハッシュが変わったときは別の理由にする。
const (
	cacheBreakExternalEdit = "transcript_external_edit"
	cacheBreakToolsUpdated = "mcp_tools_updated"
	// cacheBreakUnknown は直前の tools が不明で理由を切り分けられないとき（旧トレースからの再開）。
	cacheBreakUnknown = "unknown"
)

// cachePrefixInput はキャッシュ対象プレフィックスの入力。
type cachePrefixInput struct {
	System    string
	Tools     []provider.Tool
	FirstUser *transcript.Message
}

// cachePrefixHash は system + tools + 初回ユーザーメッセージの SHA-256 を返す（R-CCH-1 / A6）。
//
// 初回ユーザーメッセージはハーネスノート（[turn N] / [harness]）を除いた最初の user とする。
// 可変情報は末尾にしか増えないため、初回メッセージをモデルが編集しない通常ターンでは
// すべてのモデル呼び出しで同じ値になる。
func cachePrefixHash(system string, tools []provider.Tool, messages []transcript.Message) (string, error) {
	prefix := cachePrefixInput{System: system, Tools: tools}
	for index := range messages {
		message := messages[index]
		if message.Role != transcript.RoleUser || transcript.IsNote(message) {
			continue
		}
		first := message
		prefix.FirstUser = &first
		break
	}
	return hashJSON(prefix)
}

// cacheToolsHash は tools だけの SHA-256 を返す（R-CCH-5 の理由判定に使う）。
//
// prefix のハッシュが変わったとき、tools のハッシュも変わっていれば MCP のツール更新、
// 変わっていなければ transcript の外部編集と判定する。
func cacheToolsHash(tools []provider.Tool) string {
	hash, err := hashJSON(tools)
	if err != nil {
		return ""
	}
	return hash
}

// hashJSON は値の JSON 表現の SHA-256 を 16 進で返す。
func hashJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("キャッシュ対象プレフィックスの JSON 変換に失敗しました: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// cachePrefixTrace はトレースへ書くキャッシュ対象プレフィックスの値。
type cachePrefixTrace struct {
	// Hash は system + tools + 初回ユーザーメッセージの SHA-256。
	Hash string
	// ToolsHash は tools だけの SHA-256。
	ToolsHash string
	// BreakReason は前回の呼び出しからハッシュが変わった理由（R-CCH-5）。空なら変化なし。
	BreakReason string
}

// cachePrefix は今回の呼び出しのプレフィックスハッシュを計算し、前回との差を理由として返す（R-CCH-5）。
func (a *Agent) cachePrefix() cachePrefixTrace {
	tools := a.toolDefinitions()
	hash, err := cachePrefixHash(a.system, tools, a.session.Messages())
	if err != nil {
		a.logger.Warn("キャッシュ対象プレフィックスの計算に失敗しました",
			"session_id", a.session.ID(), "error", err)
		return cachePrefixTrace{}
	}
	toolsHash := cacheToolsHash(tools)
	result := cachePrefixTrace{Hash: hash, ToolsHash: toolsHash}
	if a.prefixHash != "" && hash != a.prefixHash {
		switch {
		case a.toolsHash == "":
			// 旧トレース（tools_sha256 無し）からの再開。tools が変わったのか外部編集なのかを
			// 切り分けられないため、断定せず unknown にする。
			result.BreakReason = cacheBreakUnknown
		case toolsHash != a.toolsHash:
			result.BreakReason = cacheBreakToolsUpdated
		default:
			result.BreakReason = cacheBreakExternalEdit
		}
	}
	a.prefixHash = hash
	a.toolsHash = toolsHash
	return result
}

// トレース末尾から探すときの単位と上限。
//
// 1 行は数 KB 程度なので、末尾の 1 チャンクで最後のモデル呼び出し行が見つかる。
// 見つからない場合はチャンクを倍にしながら遡り、上限まで探して空を返す。
const (
	// traceTailChunk はトレース末尾から読む最初の単位。
	traceTailChunk = 32 << 10
	// traceTailLimit はトレース末尾から探す上限。これより前の行は見ない。
	traceTailLimit = 4 << 20
)

// lastTracePrefixHash は trace.jsonl の最後のモデル呼び出し行が持つ prefix_sha256 を返す。
// 読めない・該当行が無い場合は空を返し、キャッシュ断の判定をしない。
//
// トレースは 1 ターンで何行も増えるため、全文ではなく末尾から必要量だけを逆方向に読む。
func lastTracePrefixHash(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil || info.Size() <= 0 {
		return ""
	}
	return lastPrefixHashTail(file, info.Size())
}

// lastPrefixHashTail は size バイトの読み取り元の末尾から traceTailLimit までを調べ、
// 最後のモデル呼び出し行の prefix_sha256 を返す。
//
// ファイルを行単位で区切るため、読み出し位置より手前の途中行は捨てる。
// 先頭までに該当行が無ければ空を返す。
func lastPrefixHashTail(reader io.ReaderAt, size int64) string {
	return lastModelHashTail(reader, size, modelPrefixHash)
}

// lastModelHashTail は末尾から最後のモデル呼び出し行を探し、pick が返す値を返す。
func lastModelHashTail(reader io.ReaderAt, size int64, pick func([]byte) string) string {
	var tail []byte
	chunk := int64(traceTailChunk)
	for offset := size; offset > 0 && len(tail) < traceTailLimit; {
		readSize := chunk
		if remaining := int64(traceTailLimit - len(tail)); readSize > remaining {
			// 上限を超えて読まない。
			readSize = remaining
		}
		if offset < readSize {
			readSize = offset
		}
		offset -= readSize
		buffer := make([]byte, readSize)
		if _, err := reader.ReadAt(buffer, offset); err != nil && !errors.Is(err, io.EOF) {
			return ""
		}
		grown := make([]byte, 0, len(buffer)+len(tail))
		grown = append(grown, buffer...)
		tail = append(grown, tail...)
		if hash := lastModelHashIn(tailLines(tail, offset), pick); hash != "" {
			return hash
		}
		chunk *= 2
	}
	return ""
}

// tailLines は読み出した末尾の行の並びを返す。offset が 0 より大きいとき、先頭は行の
// 途中から読んだ可能性があるため、次の改行より後ろだけを返す。
func tailLines(tail []byte, offset int64) []byte {
	if offset <= 0 {
		return tail
	}
	_, after, ok := bytes.Cut(tail, []byte{'\n'})
	if !ok {
		return nil
	}
	return after
}

// lastModelHashIn は行の並びを末尾から調べ、最後のモデル呼び出し行から pick の値を返す。
func lastModelHashIn(data []byte, pick func([]byte) string) string {
	for len(data) > 0 {
		index := bytes.LastIndexByte(data, '\n')
		line := data[index+1:]
		if index < 0 {
			line = data
			data = nil
		} else {
			data = data[:index]
		}
		if hash := pick(line); hash != "" {
			return hash
		}
	}
	return ""
}

// lastTraceToolsHash は trace.jsonl の最後のモデル呼び出し行が持つ tools_sha256 を返す。
func lastTraceToolsHash(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil || info.Size() <= 0 {
		return ""
	}
	return lastModelHashTail(file, info.Size(), modelToolsHash)
}

// modelToolsHash は 1 行がモデル呼び出し行なら tools_sha256 を返す。
func modelToolsHash(line []byte) string {
	entry, ok := parseModelLine(line)
	if !ok {
		return ""
	}
	return entry.ToolsSHA256
}

// modelPrefixHash は 1 行がモデル呼び出し行なら prefix_sha256 を返す。
func modelPrefixHash(line []byte) string {
	entry, ok := parseModelLine(line)
	if !ok {
		return ""
	}
	return entry.PrefixSHA256
}

// modelLine はモデル呼び出し行のうち、ハッシュの判定に使う項目。
type modelLine struct {
	Type         string `json:"type"`
	PrefixSHA256 string `json:"prefix_sha256"`
	ToolsSHA256  string `json:"tools_sha256"`
}

// parseModelLine は 1 行をモデル呼び出し行として読む。モデル行でなければ ok=false。
func parseModelLine(line []byte) (modelLine, bool) {
	if len(bytes.TrimSpace(line)) == 0 {
		return modelLine{}, false
	}
	var entry modelLine
	if err := json.Unmarshal(line, &entry); err != nil {
		return modelLine{}, false
	}
	return entry, entry.Type == trace.TypeModel
}
