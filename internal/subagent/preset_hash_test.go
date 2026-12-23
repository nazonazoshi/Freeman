package subagent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"freeman/internal/config"
)

// TestPresetHashUsesDescriptionAndName はプリセットハッシュが説明と名前だけから
// 作られることを確認する。
//
// provider / model / reasoning_effort を変えてもハッシュは変わらず（モデル変更で
// 親モデルが覚えたハッシュが無効にならない）、説明か名前が変われば変わる。
func TestPresetHashUsesDescriptionAndName(t *testing.T) {
	base := config.SubagentPreset{
		Name:        "レビュー係",
		Provider:    "openrouter",
		Model:       "model-a",
		Description: "高性能だが高コスト。難しい実装判断やレビュー用",
	}
	hash := presetHash(base)
	if len(hash) != 8 {
		t.Fatalf("presetHash = %q, want 8 hex 文字", hash)
	}
	if _, err := hex.DecodeString(hash); err != nil {
		t.Fatalf("presetHash = %q, want 16 進文字列: %v", hash, err)
	}

	// provider / model / effort を変えてもハッシュは変わらない。
	changedModel := base
	changedModel.Provider = "opencode-go"
	changedModel.Model = "model-b"
	changedModel.ReasoningEffort = "high"
	if got := presetHash(changedModel); got != hash {
		t.Errorf("モデル変更でハッシュが変わりました: %q / %q", hash, got)
	}

	// 説明が変わればハッシュが変わる。
	changedDescription := base
	changedDescription.Description = "安くて速い。単純な調査・要約用"
	if got := presetHash(changedDescription); got == hash {
		t.Errorf("説明変更でハッシュが変わりませんでした: %q", hash)
	}

	// 名前が変わればハッシュが変わる。
	changedName := base
	changedName.Name = "実装係"
	if got := presetHash(changedName); got == hash {
		t.Errorf("名前変更でハッシュが変わりませんでした: %q", hash)
	}

	// 前後の空白は無視する。
	spaced := base
	spaced.Name = " レビュー係 "
	spaced.Description = "高性能だが高コスト。難しい実装判断やレビュー用 "
	if got := presetHash(spaced); got != hash {
		t.Errorf("前後空白でハッシュが変わりました: %q / %q", hash, got)
	}

	// 入力は「説明 + NUL + 名前」を trim したものの SHA-256 先頭 8 桁。
	// 区切りや順序を変えるとここで落ちる。
	expected := sha256.Sum256([]byte(
		strings.TrimSpace(base.Description) + "\x00" + strings.TrimSpace(base.Name)))
	if want := hex.EncodeToString(expected[:])[:8]; hash != want {
		t.Errorf("presetHash = %q, want %q（説明 + NUL + 名前）", hash, want)
	}
}
