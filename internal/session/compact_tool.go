package session

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"freeman/internal/tool"
)

// compact_context ツール（tool_search → tool_invoke 経由）。
//
// モデルがフェーズの区切りで古いツール出力を整理するための専用ツール。
// 実体は session.CompactWithResult を再利用し、最小削減量ガードでプロンプトキャッシュを守る。
const (
	// CompactContextName は compact_context ツールの名前。
	CompactContextName = "compact_context"
	// DefaultMinSavedTokens はツール呼び出し時の既定最小削減トークン数。
	// 序盤の小さなコンテキストでキャッシュを破壊するのを防ぐ。
	DefaultMinSavedTokens = 20_000
	// defaultCompactKeepRecentTokens は設定値が 0 以下のときや未指定時のフォールバック値（基本は設定値を使う）。
	defaultCompactKeepRecentTokens = 20_000
)

const compactContextDescription = "Compact older tool outputs in this session (compact / compress / clean / cleanup / context / phase boundary / コンパクション / 圧縮 / クリーン / クリーンツール / 整理 / コンテキスト削減) " +
	"by replacing old tool results with short placeholders while preserving recent outputs, full-output file paths, system prompt, user messages, and tool_call/tool pairs. " +
	"Safe to call at the end of a major phase or after large exploration in a long single turn. " +
	"Includes a minimum-savings guard (default 20000 estimated tokens): if savings are smaller, nothing is modified so prompt cache stays intact. " +
	"Do not call after every small edit. Use this instead of history_edit for routine context compaction (history_edit is only for explicit user requests)."

const compactContextParameters = `{
  "type": "object",
  "properties": {
    "keep_recent_tokens": {
      "type": "integer",
      "description": "Approximate tokens of the most recent tool outputs to keep intact. Omit to use the configured default."
    },
    "min_saved_tokens": {
      "type": "integer",
      "description": "Minimum estimated tokens that must be saved before compacting; below this threshold the call is a no-op to preserve prompt cache. Omit for default (20000)."
    },
    "dry_run": {
      "type": "boolean",
      "description": "If true, report how many tool outputs and approximate tokens would be compacted without modifying history."
    }
  },
  "additionalProperties": false
}`

// CompactContextTool は compact_context ツール。
type CompactContextTool struct {
	session          *Session
	enabled          bool
	keepRecentTokens int
}

var _ tool.Tool = (*CompactContextTool)(nil)

// NewCompactContextTool はセッションと既定設定を束ねた compact_context ツールを作る。
func NewCompactContextTool(sess *Session, enabled bool, keepRecentTokens int) *CompactContextTool {
	if keepRecentTokens <= 0 {
		keepRecentTokens = defaultCompactKeepRecentTokens
	}
	return &CompactContextTool{
		session:          sess,
		enabled:          enabled,
		keepRecentTokens: keepRecentTokens,
	}
}

// Definition はツール定義を返す。
func (t *CompactContextTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        CompactContextName,
		Description: compactContextDescription,
		Parameters:  json.RawMessage(compactContextParameters),
	}
}

type compactContextArgs struct {
	KeepRecentTokens *int  `json:"keep_recent_tokens,omitempty"`
	MinSavedTokens   *int  `json:"min_saved_tokens,omitempty"`
	DryRun           *bool `json:"dry_run,omitempty"`
}

// Execute は古いツール出力の省略（または見積もり）を実行する。
func (t *CompactContextTool) Execute(ctx context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	var decoded compactContextArgs
	if err := decodeHistoryArgs(args, &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", CompactContextName, err)
	}
	keepRecent := t.keepRecentTokens
	if keepRecent <= 0 {
		keepRecent = defaultCompactKeepRecentTokens
	}
	if decoded.KeepRecentTokens != nil {
		if *decoded.KeepRecentTokens <= 0 {
			return tool.Fail("%s: keep_recent_tokens は 1 以上で指定してください: %d", CompactContextName, *decoded.KeepRecentTokens)
		}
		keepRecent = *decoded.KeepRecentTokens
	}
	minSaved := DefaultMinSavedTokens
	if decoded.MinSavedTokens != nil {
		if *decoded.MinSavedTokens < 0 {
			return tool.Fail("%s: min_saved_tokens は 0 以上で指定してください: %d", CompactContextName, *decoded.MinSavedTokens)
		}
		minSaved = *decoded.MinSavedTokens
	}
	dryRun := decoded.DryRun != nil && *decoded.DryRun
	result, err := t.session.CompactWithResult(ctx, CompactOptions{
		KeepRecentTokens: keepRecent,
		Enabled:          t.enabled,
		SuppressNote:     true,
		MinSavedTokens:   minSaved,
		DryRun:           dryRun,
	})
	if err != nil {
		return tool.Fail("%s: %v", CompactContextName, err)
	}
	return tool.Outcome{Text: compactContextOutcome(result, minSaved, dryRun)}, nil
}

// compactContextOutcome は実行結果をモデル向けの短い案内文にする。
func compactContextOutcome(result CompactResult, minSaved int, dryRun bool) string {
	if result.Skipped {
		switch result.Reason {
		case "disabled":
			return "スキップしました: compaction.enabled が false のため実行されません。"
		case "no_keep_recent":
			return "スキップしました: keep_recent_tokens が 0 以下のため実行されません。"
		case "below_min_saved":
			return fmt.Sprintf("スキップしました（プロンプトキャッシュ保護）: 削減見込みは推定約 %s トークンで最小閾値 %s トークン未満です（履歴は変更していません）。",
				formatGroupedInt(result.SavedTokens), formatGroupedInt(minSaved))
		case "nothing_to_compact":
			return "スキップしました: 直近保持枠より前の省略可能なツール出力がありません。"
		default:
			return fmt.Sprintf("スキップしました: %s", result.Reason)
		}
	}
	if dryRun {
		message := fmt.Sprintf("圧縮見積もり（未実行）: %d 件・推定約 %s トークン削減可能（直近約 %s トークン保持、最小閾値 %s トークン）",
			result.Replaced, formatGroupedInt(result.SavedTokens), formatGroupedInt(result.KeptTokens), formatGroupedInt(minSaved))
		if result.SavedTokens < minSaved {
			message += "。最小閾値未満のため実行時はスキップされます"
		}
		return message
	}
	return fmt.Sprintf("古いツール出力を省略しました: %d 件（推定約 %s トークン削減、直近約 %s トークン保持）",
		result.Replaced, formatGroupedInt(result.SavedTokens), formatGroupedInt(result.KeptTokens))
}

// formatGroupedInt は非負整数をカンマ区切りにする。
func formatGroupedInt(value int) string {
	digits := strconv.Itoa(value)
	if len(digits) <= 3 {
		return digits
	}
	var builder strings.Builder
	first := len(digits) % 3
	if first == 0 {
		first = 3
	}
	builder.WriteString(digits[:first])
	for index := first; index < len(digits); index += 3 {
		builder.WriteByte(',')
		builder.WriteString(digits[index : index+3])
	}
	return builder.String()
}
