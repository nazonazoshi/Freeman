package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"freeman/internal/fsutil"
)

// ErrCorrupt は transcript が構文またはスキーマとして不正であることを表す。
var ErrCorrupt = errors.New("transcript が破損しています")

// CorruptionError は破損の理由を持つ。errors.Is(err, ErrCorrupt) で判定できる。
type CorruptionError struct {
	Reason string
}

// Error は破損理由を返す。
func (e *CorruptionError) Error() string {
	return fmt.Sprintf("%s: %s", ErrCorrupt.Error(), e.Reason)
}

// Unwrap は ErrCorrupt を返す。
func (e *CorruptionError) Unwrap() error { return ErrCorrupt }

// corrupt は理由付きの破損エラーを返す。
func corrupt(format string, args ...any) error {
	return &CorruptionError{Reason: fmt.Sprintf(format, args...)}
}

// Parse は transcript.json のバイト列を検証してメッセージ配列を返す。
// トップレベルが配列でない場合や、role・content・tool 呼び出しの対応が不正な場合は
// ErrCorrupt を返す。
func Parse(data []byte) ([]Message, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, corrupt("トップレベルがメッセージ配列ではありません")
	}
	var messages []Message
	if err := json.Unmarshal(trimmed, &messages); err != nil {
		return nil, corrupt("JSON を解析できません: %v", err)
	}
	if messages == nil {
		messages = []Message{}
	}
	if err := Validate(messages); err != nil {
		return nil, err
	}
	return messages, nil
}

// Validate はメッセージ配列のスキーマを検証する。
func Validate(messages []Message) error {
	declared := make(map[string]struct{})
	answered := make(map[string]struct{})
	for i, message := range messages {
		if err := validateMessage(message, declared, answered); err != nil {
			return corrupt("%d 番目のメッセージ: %v", i, err)
		}
	}
	return nil
}

// ValidateToolCall は 1 件のツール呼び出しの形式を検証する。
// 履歴全体との ID 重複はここでは判定しない。
func ValidateToolCall(call ToolCall) error {
	if call.ID == "" {
		return fmt.Errorf("tool_call の id が空です")
	}
	if call.Type != "function" {
		return fmt.Errorf("tool_call の type が function ではありません: %q", call.Type)
	}
	if call.Function.Name == "" {
		return fmt.Errorf("tool_call の function.name が空です: %s", call.ID)
	}
	if !json.Valid([]byte(call.Function.Arguments)) {
		return fmt.Errorf("tool_call の function.arguments が JSON ではありません: %s", call.ID)
	}
	return nil
}

// ValidateToolCalls は同一メッセージ・同一応答内のツール呼び出しを検証する。
// ID の重複は呼び出し列の中だけで判定し、履歴全体との突き合わせは行わない。
func ValidateToolCalls(calls []ToolCall) error {
	seen := make(map[string]struct{}, len(calls))
	for _, call := range calls {
		if err := ValidateToolCall(call); err != nil {
			return err
		}
		if _, ok := seen[call.ID]; ok {
			return fmt.Errorf("tool_call の id が重複しています: %s", call.ID)
		}
		seen[call.ID] = struct{}{}
	}
	return nil
}

// validateMessage は 1 件のメッセージを検証し、ツール呼び出しの対応を更新する。
func validateMessage(message Message, declared, answered map[string]struct{}) error {
	switch message.Role {
	case RoleUser:
		if message.ToolCallID != "" || len(message.ToolCalls) > 0 {
			return fmt.Errorf("user メッセージにツール呼び出しがあります")
		}
		if message.Reasoning != nil {
			return fmt.Errorf("user メッセージに推論内容があります")
		}
		if message.Content.Empty() {
			return fmt.Errorf("user メッセージの content が空です")
		}
		return validateContent(message.Content)
	case RoleAssistant:
		if message.ToolCallID != "" {
			return fmt.Errorf("assistant メッセージに tool_call_id があります")
		}
		if message.Content.Empty() && len(message.ToolCalls) == 0 {
			return fmt.Errorf("assistant メッセージに本文もツール呼び出しもありません")
		}
		if err := validateContent(message.Content); err != nil {
			return err
		}
		if err := validateReasoning(message.Reasoning); err != nil {
			return err
		}
		for _, call := range message.ToolCalls {
			if err := ValidateToolCall(call); err != nil {
				return err
			}
			if _, ok := declared[call.ID]; ok {
				return fmt.Errorf("tool_call の id が重複しています: %s", call.ID)
			}
			declared[call.ID] = struct{}{}
		}
		return nil
	case RoleTool:
		if message.ToolCallID == "" {
			return fmt.Errorf("tool メッセージに tool_call_id がありません")
		}
		if len(message.ToolCalls) > 0 {
			return fmt.Errorf("tool メッセージにツール呼び出しがあります")
		}
		if message.Reasoning != nil {
			return fmt.Errorf("tool メッセージに推論内容があります")
		}
		if err := validateContent(message.Content); err != nil {
			return err
		}
		if _, ok := declared[message.ToolCallID]; !ok {
			return fmt.Errorf("tool メッセージが未定義の呼び出しを参照しています: %s", message.ToolCallID)
		}
		if _, ok := answered[message.ToolCallID]; ok {
			return fmt.Errorf("tool メッセージの結果が重複しています: %s", message.ToolCallID)
		}
		answered[message.ToolCallID] = struct{}{}
		return nil
	default:
		return fmt.Errorf("role が user/assistant/tool ではありません: %q", message.Role)
	}
}

// validateReasoning は再送用の推論内容を検証する。
// Field が既知の受信フィールド名で、Text が空でないことを確認する。
func validateReasoning(reasoning *Reasoning) error {
	if reasoning == nil {
		return nil
	}
	if reasoning.Text == "" {
		return fmt.Errorf("推論内容の text が空です")
	}
	if slices.Contains(ReasoningFields, reasoning.Field) {
		return nil
	}
	return fmt.Errorf("推論内容の field が不正です: %q", reasoning.Field)
}

// validateContent は content（文字列または part 配列）を検証する。
func validateContent(content Content) error {
	if !content.IsParts() {
		return nil
	}
	if len(content.parts) == 0 {
		return fmt.Errorf("content part 配列が空です")
	}
	for _, part := range content.parts {
		switch part.Type {
		case "text":
			if part.Text == "" {
				return fmt.Errorf("text part が空です")
			}
			if part.ImageURL != nil {
				return fmt.Errorf("text part に image_url があります")
			}
		case "image_url":
			if part.ImageURL == nil || part.ImageURL.URL == "" {
				return fmt.Errorf("image_url part の url が空です")
			}
			if part.Text != "" {
				return fmt.Errorf("image_url part に text があります")
			}
		default:
			return fmt.Errorf("content part の type が不正です: %q", part.Type)
		}
	}
	return nil
}

// Marshal はメッセージ配列を整形 JSON（末尾改行付き）へ変換する。
func Marshal(messages []Message) ([]byte, error) {
	if messages == nil {
		messages = []Message{}
	}
	data, err := json.MarshalIndent(messages, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("transcript の JSON 変換に失敗しました: %w", err)
	}
	return append(data, '\n'), nil
}

// Hash はバイト列の sha256 を小文字 hex で返す。
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// File はセッションの transcript.json と last-good のパスを束ねる。
type File struct {
	// Path は transcript.json の絶対パス。
	Path string
	// LastGoodPath は transcript.last-good.json の絶対パス。
	LastGoodPath string
}

// Read は transcript.json のバイト列を返す。無ければ fs.ErrNotExist を包む。
func (f File) Read() ([]byte, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("transcript.json がありません: %s: %w", f.Path, err)
		}
		return nil, fmt.Errorf("transcript.json の読み込みに失敗しました: %s: %w", f.Path, err)
	}
	return data, nil
}

// ReadLastGood は last-good を検証して返す。無い・破損している場合はエラー。
func (f File) ReadLastGood() ([]Message, error) {
	data, err := os.ReadFile(f.LastGoodPath)
	if err != nil {
		return nil, fmt.Errorf("transcript.last-good.json の読み込みに失敗しました: %s: %w", f.LastGoodPath, err)
	}
	return Parse(data)
}

// Write は transcript.json を原子的に置き換える。
func (f File) Write(data []byte) error {
	return WriteFile(f.Path, data)
}

// WriteLastGood は last-good を原子的に置き換える。
func (f File) WriteLastGood(data []byte) error {
	return WriteFile(f.LastGoodPath, data)
}

// WriteFile は同一ディレクトリの一時ファイル＋rename で data を書き込む。
// ファイルは 0600、ディレクトリは fsync する。
func WriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("一時ファイルの作成に失敗しました: %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("一時ファイルの権限設定に失敗しました: %s: %w", tmpName, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("書き込みに失敗しました: %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync に失敗しました: %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("一時ファイルのクローズに失敗しました: %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename に失敗しました: %s: %w", path, err)
	}
	// rename の永続化にはディレクトリの fsync が要る（Windows は何もしない）。
	return fsutil.SyncDir(dir)
}
