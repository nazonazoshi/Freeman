package session

import (
	"context"
	"fmt"
	"strings"

	"freeman/internal/transcript"
)

// コンパクション（R-AGT-11）。
//
// 古いツール結果を定型文へ置き換えてコンテキストを縮める。置き換えるのは
// tool メッセージだけで、system・tools・初回ユーザーメッセージは触らない。
// したがってキャッシュ対象プレフィックス（R-CCH-1）は変わらない。
const (
	// compactedToolResult は要約したツール結果の本文（全文パス無し）。
	compactedToolResult = "[以前のツール出力は省略しました]"
	// compactedToolResultWithPathPrefix は全文パス付き省略文の接頭辞。
	compactedToolResultWithPathPrefix = "[以前のツール出力は省略しました。全文: "
	// compactedToolResultWithPathSuffix は全文パス付き省略文の接尾辞。
	compactedToolResultWithPathSuffix = "]"
	// truncatedMarkerPrefix は tool.Truncate が末尾へ付ける全文パス案内マーカーの接頭辞。
	truncatedMarkerPrefix = "…[truncated; full output: "
	// truncatedMarkerSuffix は tool.Truncate が末尾へ付ける全文パス案内マーカーの接尾辞。
	truncatedMarkerSuffix = "]"
	// compactNote は 1 回のコンパクションにつき 1 度だけ末尾へ追記する通知。
	compactNote = "[harness] 古いツール出力を省略してコンテキストを圧縮しました。"
)

// CompactOptions はコンパクションの入力。
type CompactOptions struct {
	// KeepRecentTokens は直近に残すおおよそのトークン数。0 なら何もしない。
	KeepRecentTokens int
	// Enabled が false なら何もしない。
	Enabled bool
	// SuppressNote が true のとき、末尾への [harness] 通知追記を省略する（ターン中圧縮用）。
	SuppressNote bool
	// MinSavedTokens は実行に必要な最小推定削減トークン数。
	// 0 なら下限チェックなし（既存動作）。
	// 置き換え対象の削減見込み合計がこれを下回る場合は何も書き換えず Skipped=true を返す。
	MinSavedTokens int
	// DryRun が true のときは履歴を変更せず、置換件数と削減見込みトークン数だけ返す。
	DryRun bool
}

// CompactResult はコンパクション（または事前見積もり）の結果。
type CompactResult struct {
	// Replaced は省略した（DryRun 時は省略対象の）tool メッセージ件数。
	Replaced int
	// SavedTokens は省略前後の推定トークン差分合計。
	SavedTokens int
	// KeptTokens は直近保持枠として残した tool メッセージの推定トークン合計。
	KeptTokens int
	// Skipped は MinSavedTokens 未満などのガードで実行を見送ったとき true。
	Skipped bool
	// Reason は Skipped=true の理由（"disabled" / "no_keep_recent" / "below_min_saved" / "nothing_to_compact"）。
	Reason string
}

// compactCandidate は省略対象の 1 件。
type compactCandidate struct {
	index       int
	replacement string
}

// Compact は古いツール結果を省略し、置き換えた件数を返す（R-AGT-11）。
func (s *Session) Compact(ctx context.Context, opts CompactOptions) (int, error) {
	result, err := s.CompactWithResult(ctx, opts)
	if err != nil {
		return 0, err
	}
	return result.Replaced, nil
}

// CompactWithResult は古いツール結果を省略し、結果の詳細を返す（R-AGT-11）。
//
// 直近 KeepRecentTokens 分（ASCII ルーン 1/4・非 ASCII ルーン 1 トークン相当で概算）は残し、
// それより前の tool メッセージの本文を定型文へ置き換える。既に省略済みのメッセージは直近枠に
// 加算しない。置き換え対象の収集とガード判定を先に行い、ガードで見送るときは履歴も投影も
// 一切変更しない（プロンプトキャッシュ保護）。置き換えたときは SuppressNote が false なら
// [harness] 通知を 1 回だけ末尾へ追記する。呼び出し後は Sync でファイルと DB を更新する。
func (s *Session) CompactWithResult(ctx context.Context, opts CompactOptions) (CompactResult, error) {
	if !opts.Enabled {
		return CompactResult{Skipped: true, Reason: "disabled"}, nil
	}
	if opts.KeepRecentTokens <= 0 {
		return CompactResult{Skipped: true, Reason: "no_keep_recent"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var candidates []compactCandidate
	var tailTokens int
	totalSaved := 0
	for index := len(s.items) - 1; index >= 0; index-- {
		message := s.items[index]
		if message.Role != transcript.RoleTool {
			continue
		}
		text := message.Content.Text()
		if IsCompacted(text) {
			continue
		}
		msgTokens := estimateTokens(text)
		if tailTokens+msgTokens <= opts.KeepRecentTokens {
			tailTokens += msgTokens
			continue
		}
		replacement := compactedText(text)
		savedTokens := max(msgTokens-estimateTokens(replacement), 0)
		candidates = append(candidates, compactCandidate{
			index:       index,
			replacement: replacement,
		})
		totalSaved += savedTokens
	}
	if len(candidates) == 0 {
		return CompactResult{KeptTokens: tailTokens, Skipped: true, Reason: "nothing_to_compact"}, nil
	}
	if opts.DryRun {
		return CompactResult{
			Replaced:    len(candidates),
			SavedTokens: totalSaved,
			KeptTokens:  tailTokens,
		}, nil
	}
	// 最小削減量に届かない場合は履歴・投影・通知のいずれも変更せず no-op にする。
	if opts.MinSavedTokens > 0 && totalSaved < opts.MinSavedTokens {
		return CompactResult{
			SavedTokens: totalSaved,
			KeptTokens:  tailTokens,
			Skipped:     true,
			Reason:      "below_min_saved",
		}, nil
	}
	for _, candidate := range candidates {
		s.items[candidate.index].Content = transcript.TextContent(candidate.replacement)
	}
	// 既存項目を書き換えたため、DB 投影は差分追記ではなく全再構築にする（R-SES-3）。
	s.projectionDirty = true
	if !opts.SuppressNote {
		// 通知は末尾へ 1 回だけ追記する（R-STS-2）。
		s.pending = append(s.pending, pendingMessage{
			message: transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent(compactNote)},
		})
	}
	if _, err := s.syncLocked(ctx); err != nil {
		return CompactResult{}, fmt.Errorf("コンパクションの同期に失敗しました: %w", err)
	}
	s.logger.Info("古いツール出力を省略しました",
		"session_id", s.id,
		"replaced", len(candidates),
		"saved_tokens", totalSaved,
		"keep_recent_tokens", opts.KeepRecentTokens)
	return CompactResult{
		Replaced:    len(candidates),
		SavedTokens: totalSaved,
		KeptTokens:  tailTokens,
	}, nil
}

// CompactNote はコンパクションの通知本文を返す（テスト・表示用）。
func CompactNote() string { return compactNote }

// CompactedToolResult は省略したツール結果の本文を返す（テスト・表示用）。
func CompactedToolResult() string { return compactedToolResult }

// IsCompacted は本文が省略済みのツール結果かを返す。
func IsCompacted(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == compactedToolResult {
		return true
	}
	return strings.HasPrefix(trimmed, compactedToolResultWithPathPrefix) &&
		strings.HasSuffix(trimmed, compactedToolResultWithPathSuffix)
}

// compactedText は元のツール結果に応じた省略文を返す。
// tool.Truncate が付与した全文パスマーカーがあれば、そのパスだけを保持する。
func compactedText(original string) string {
	if path := extractFullOutputPath(original); path != "" {
		return compactedToolResultWithPathPrefix + path + compactedToolResultWithPathSuffix
	}
	return compactedToolResult
}

// extractFullOutputPath は末尾の …[truncated; full output: <path>] からパスを取り出す。
func extractFullOutputPath(text string) string {
	_, rest, found := strings.CutLast(text, truncatedMarkerPrefix)
	if !found {
		return ""
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasSuffix(rest, truncatedMarkerSuffix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(rest, truncatedMarkerSuffix))
}

// estimateTokens はテキストのおおよそのトークン数を返す。
// ASCII ルーンは 1/4 トークン相当、非 ASCII ルーン（日本語等）は 1 トークン相当で合算し切り上げる。
func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	ascii := 0
	nonASCII := 0
	for _, r := range text {
		if r < 0x80 {
			ascii++
		} else {
			nonASCII++
		}
	}
	return max((ascii+3)/4+nonASCII, 1)
}
