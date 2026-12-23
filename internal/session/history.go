package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"freeman/internal/attachment"
	"freeman/internal/db"
	"freeman/internal/transcript"
)

// 履歴の編集・確認（history_inspect / history_edit の土台）。
//
// モデルが transcript.json を直接編集すると JSON 構文やツール呼び出しの
// 対応を壊しうるため、編集はこの層で構造化操作として受け付け、検証を
// 通ったものだけを原子的に適用する。直接編集の検出・採用・復元は
// Sync のまま残し、安全弁として働く。

// 履歴編集の上限。
const (
	// maxHistoryOps は 1 回の history_edit で受け付ける操作数の上限。
	maxHistoryOps = 50
	// maxHistoryIndexes は delete 1 操作で受け付ける indexes の上限。
	maxHistoryIndexes = 200
	// maxHistorySpan は replace_range 1 操作の範囲件数の上限。
	maxHistorySpan = 200
	// maxHistoryInspectMessages は history_inspect が 1 回に返す明細の上限。
	maxHistoryInspectMessages = 200
	// maxHistoryTruncateChars は truncate の max_chars の上限。
	maxHistoryTruncateChars = 200000
	// maxHistoryTextRunes は置換・要約テキスト 1 件の上限（文字数）。
	maxHistoryTextRunes = 20000
	// maxHistoryPreviewRunes は history_inspect が返すプレビューの上限。
	maxHistoryPreviewRunes = 120
	// maxHistoryFullTextMsgRunes は full_text=true 時の 1 メッセージあたりの本文上限（文字数）。
	maxHistoryFullTextMsgRunes = 8000
	// maxHistoryFullTextTotalRunes は full_text=true 時の 1 呼び出しあたりの合計本文上限（文字数）。
	maxHistoryFullTextTotalRunes = 40000
)

// sessionIDExactPattern は外部参照で受け付けるセッション ID の完全一致形式（B0）。
var sessionIDExactPattern = regexp.MustCompile("^" + sessionIDPrefix + `\d{8}-\d{6}-[0-9a-f]{8}$`)

// HistoryMessageInfo は history_inspect が返す 1 メッセージの概要。
type HistoryMessageInfo struct {
	// Index は transcript 配列内の位置（0 起点）。history_edit の指定に使う。
	Index int `json:"index"`
	// Role は user / assistant / tool。
	Role string `json:"role"`
	// Chars は本文の文字数。
	Chars int `json:"chars"`
	// Preview は本文の先頭プレビュー。
	Preview string `json:"preview"`
	// ToolCallID は role=tool のときに親の呼び出し ID。
	ToolCallID string `json:"tool_call_id,omitempty"`
	// ToolNames は assistant のツール呼び出し名。
	ToolNames []string `json:"tool_names,omitempty"`
	// Protected は編集・削除の対象にできない発言か（先頭の <context> つき初回メッセージのみ）。
	Protected bool `json:"protected,omitempty"`
	// Compacted は古いツール結果として省略済みか。
	Compacted bool `json:"compacted,omitempty"`
	// HasImage は画像 part を含むか（削除・範囲置換で画像も消える）。
	HasImage bool `json:"has_image,omitempty"`
	// Content は full_text=true のときの本文（上限つき）。
	Content string `json:"content,omitempty"`
}

// HistoryInspect は history_inspect の結果。
type HistoryInspect struct {
	// SessionID は実際に参照したセッション ID。
	SessionID string `json:"session_id,omitempty"`
	// ReadOnly は他セッションの読み取り専用参照か。
	ReadOnly bool `json:"read_only,omitempty"`
	// Running は対象セッションが実行中と判定できたか（内容はスナップショット）。
	Running bool `json:"running,omitempty"`
	// Truncated は full_text=true で文字数上限による切り詰めが発生したか。
	Truncated bool `json:"truncated,omitempty"`
	// Total はメッセージ総数。
	Total int `json:"total"`
	// ByRole は role 別の件数。
	ByRole map[string]int `json:"by_role"`
	// TotalChars は本文の総文字数。
	TotalChars int `json:"total_chars"`
	// Valid は transcript が検証を通るか。
	Valid bool `json:"valid"`
	// ValidationError は検証に落ちた理由。妥当なときは空。
	ValidationError string `json:"validation_error,omitempty"`
	// Compacted は省略済みツール結果の件数。
	Compacted int `json:"compacted"`
	// Unanswered は結果がまだ無いツール呼び出し ID。
	Unanswered []string `json:"unanswered,omitempty"`
	// Messages は対象範囲の概要。
	Messages []HistoryMessageInfo `json:"messages"`
}

// HistoryEditOp は history_edit の 1 操作。
type HistoryEditOp struct {
	// Op は delete / replace_text / truncate / replace_range。
	Op string `json:"op"`
	// Indexes は delete の対象。スナップショット時点の index。
	Indexes []int `json:"indexes,omitempty"`
	// Index は replace_text / truncate の対象。
	Index *int `json:"index,omitempty"`
	// From / To は replace_range の範囲（両端を含む）。
	From *int `json:"from,omitempty"`
	To   *int `json:"to,omitempty"`
	// Text は replace_text の新しい本文、replace_range の要約本文。
	Text string `json:"text,omitempty"`
	// MaxChars は truncate の上限文字数。
	MaxChars *int `json:"max_chars,omitempty"`
}

// HistoryEditResult は history_edit の結果。
type HistoryEditResult struct {
	// Deleted は削除したメッセージ件数。
	Deleted int `json:"deleted"`
	// Replaced は本文を置換した件数（replace_range を含む）。
	Replaced int `json:"replaced"`
	// Truncated は切り詰めた件数。
	Truncated int `json:"truncated"`
	// Before / After は操作前後のメッセージ件数。
	Before int `json:"before"`
	After  int `json:"after"`
	// SavedChars は本文の削減文字数（要約の追記分を除く概算）。
	SavedChars int `json:"saved_chars"`
}

// InspectOptions は history_inspect の検索・表示オプション。
type InspectOptions struct {
	// From / To は transcript の index 範囲（0 起点・両端を含む）。nil は既定範囲。
	From *int
	To   *int
	// Role は user / assistant / tool で絞り込む。空なら全ロール。
	Role string
	// FullText が true なら各メッセージの本文（上限つき）を含める。
	FullText bool
	// Query が非空なら大文字小文字を区別しない部分一致で本文を検索する。
	Query string
}

// InspectHistory はディスク側の状態を同期してから履歴の概要を返す。
//
// from / to が nil のときは末尾 20 件を返す。範囲は transcript の
// index（0 起点）で指定する。role を指定すると一覧だけを絞る。
func (s *Session) InspectHistory(ctx context.Context, from, to *int, role string) (HistoryInspect, error) {
	return s.InspectHistoryWithOptions(ctx, InspectOptions{From: from, To: to, Role: role})
}

// InspectHistoryWithOptions はディスク側の状態を同期してから指定オプションで履歴の概要を返す。
func (s *Session) InspectHistoryWithOptions(ctx context.Context, opts InspectOptions) (HistoryInspect, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.syncLocked(ctx); err != nil {
		return HistoryInspect{}, fmt.Errorf("履歴の同期に失敗しました: %w", err)
	}
	check, err := summarizeHistoryWithOptions(s.items, opts)
	if err != nil {
		return HistoryInspect{}, err
	}
	check.SessionID = s.id
	return check, nil
}

// InspectExternalSession は他セッションの transcript.json を読み取り専用で参照する。
//
// 対象セッションの DB 投影・last-good・ハッシュ・インメモリロックには一切触れない。
func InspectExternalSession(
	ctx context.Context,
	home, sessionID string,
	opts InspectOptions,
	runningChecker func(context.Context, string) (bool, error),
) (HistoryInspect, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return HistoryInspect{}, fmt.Errorf("FREEMAN_HOME が設定されていないため他セッションを参照できません")
	}
	sessionID = strings.TrimSpace(sessionID)
	if !sessionIDExactPattern.MatchString(sessionID) {
		return HistoryInspect{}, fmt.Errorf("セッション ID の形式が不正です: %q", sessionID)
	}
	dir := filepath.Join(home, sessionsDirName, sessionID)
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			trashDir := filepath.Join(home, trashDirName, sessionID)
			if _, trashErr := os.Lstat(trashDir); trashErr == nil {
				return HistoryInspect{}, fmt.Errorf("セッション %s はゴミ箱に移動されています（削除済み）", sessionID)
			}
			return HistoryInspect{}, fmt.Errorf("セッション %s が見つかりません", sessionID)
		}
		return HistoryInspect{}, fmt.Errorf("セッション %s の確認に失敗しました: %w", sessionID, err)
	}
	if !dirInfo.IsDir() {
		return HistoryInspect{}, fmt.Errorf("セッション %s のディレクトリが通常ディレクトリではありません", sessionID)
	}
	transcriptPath := filepath.Join(dir, transcriptFileName)
	fileInfo, err := os.Lstat(transcriptPath)
	if err != nil || !fileInfo.Mode().IsRegular() {
		return HistoryInspect{}, fmt.Errorf("セッション %s の transcript.json が見つからないか通常ファイルではありません", sessionID)
	}
	data, err := os.ReadFile(transcriptPath)
	if err != nil {
		return HistoryInspect{}, fmt.Errorf("セッション %s の transcript.json の読み込みに失敗しました: %w", sessionID, err)
	}
	messages, err := parseTranscript(data)
	if err != nil {
		return HistoryInspect{}, fmt.Errorf("セッション %s の transcript.json を読み込めませんでした（破損または書き込み中の可能性があります）: %w", sessionID, err)
	}
	check, err := summarizeHistoryWithOptions(messages, opts)
	if err != nil {
		return HistoryInspect{}, err
	}
	check.SessionID = sessionID
	check.ReadOnly = true
	if runningChecker != nil {
		if running, runErr := runningChecker(ctx, sessionID); runErr == nil && running {
			check.Running = true
		}
	}
	return check, nil
}

// summarizeHistoryWithOptions は messages の概要・検索結果を作る（検証込み）。
func summarizeHistoryWithOptions(messages []transcript.Message, opts InspectOptions) (HistoryInspect, error) {
	queryLower := strings.ToLower(strings.TrimSpace(opts.Query))
	lo, hi, err := historyRangeForInspect(len(messages), opts.From, opts.To, queryLower != "")
	if err != nil {
		return HistoryInspect{}, err
	}
	check := HistoryInspect{
		Total:      len(messages),
		ByRole:     map[string]int{},
		Unanswered: unansweredIDs(messages),
	}
	if err := transcript.Validate(messages); err != nil {
		check.ValidationError = err.Error()
	} else {
		check.Valid = true
	}
	protected := historyProtectedIndexes(messages)
	remainingFullText := maxHistoryFullTextTotalRunes
	for index, message := range messages {
		check.ByRole[message.Role]++
		text := message.Content.Text()
		check.TotalChars += runeLen(text)
		compacted := message.Role == transcript.RoleTool && IsCompacted(text)
		if compacted {
			check.Compacted++
		}
		if index < lo || index > hi {
			continue
		}
		if opts.Role != "" && message.Role != opts.Role {
			continue
		}
		if queryLower != "" && !strings.Contains(strings.ToLower(text), queryLower) {
			continue
		}
		if len(check.Messages) >= maxHistoryInspectMessages {
			check.Truncated = true
			continue
		}
		info := HistoryMessageInfo{
			Index:     index,
			Role:      message.Role,
			Chars:     runeLen(text),
			Preview:   previewText(text),
			Protected: protected[index],
			Compacted: compacted,
			HasImage:  hasImagePart(message),
		}
		if opts.FullText {
			content, truncated, consumed := clipFullText(text, remainingFullText)
			info.Content = content
			remainingFullText -= consumed
			if truncated {
				check.Truncated = true
			}
		}
		if message.ToolCallID != "" {
			info.ToolCallID = message.ToolCallID
		}
		for _, call := range message.ToolCalls {
			info.ToolNames = append(info.ToolNames, call.Function.Name)
		}
		check.Messages = append(check.Messages, info)
	}
	if check.Messages == nil {
		check.Messages = []HistoryMessageInfo{}
	}
	return check, nil
}

// clipFullText は full_text=true 時の本文を 1 メッセージ上限・合計上限に収める。
func clipFullText(text string, remaining int) (out string, truncated bool, consumed int) {
	if remaining <= 0 {
		return "[…省略: 合計文字数の上限を超えました]", true, 0
	}
	runes := []rune(text)
	if len(runes) > maxHistoryFullTextMsgRunes {
		runes = runes[:maxHistoryFullTextMsgRunes]
		if len(runes) > remaining {
			return string(runes[:remaining]) + "\n[…切り詰め: 合計文字数の上限を超えました]", true, remaining
		}
		return string(runes) + "\n[…切り詰め: 1メッセージの上限を超えました]", true, len(runes)
	}
	if len(runes) > remaining {
		return string(runes[:remaining]) + "\n[…切り詰め: 合計文字数の上限を超えました]", true, remaining
	}
	return text, false, len(runes)
}

// historyRangeForInspect は検索有無に応じて対象範囲を決める。
// query 指定時に範囲が省略された場合は全件を走査する（結果件数は呼び出し側で上限適用）。
func historyRangeForInspect(total int, from, to *int, hasQuery bool) (int, int, error) {
	if hasQuery && from == nil && to == nil {
		if total == 0 {
			return 0, -1, nil
		}
		return 0, total - 1, nil
	}
	return historyRange(total, from, to)
}

// historyRange は check の対象範囲を決める（nil は末尾 20 件）。範囲外はエラー。
func historyRange(total int, from, to *int) (int, int, error) {
	if total == 0 {
		if from != nil || to != nil {
			return 0, -1, fmt.Errorf("履歴が空なのに範囲が指定されています")
		}
		return 0, -1, nil
	}
	lo, hi := 0, total-1
	if from == nil && to == nil {
		return max(0, total-20), hi, nil
	}
	if from != nil {
		lo = *from
	}
	if to != nil {
		hi = *to
	}
	if lo < 0 || hi >= total || lo > hi {
		return 0, -1, fmt.Errorf("範囲 %d..%d が不正です（履歴は 0..%d です）", lo, hi, total-1)
	}
	if hi-lo+1 > maxHistoryInspectMessages {
		return 0, -1, fmt.Errorf("範囲が広すぎます（上限 %d 件、指定 %d 件）。from_index と to_index を絞ってください", maxHistoryInspectMessages, hi-lo+1)
	}
	return lo, hi, nil
}

// historyProtectedIndexes は history_edit で編集・削除できないメッセージを返す。
//
// 保護するのは先頭の <context> つき初回メッセージだけである（セッションの
// 環境情報を持ち、消すと次のモデル呼び出しで再送もできない）。それ以外の
// 利用者の発言（[user] 差し込みを含む）・システム注記は削除できる。
// 本文置換・切り詰めは、なりすまし防止のため user のままで禁じる
// （historyBodyImmutableIndexes 参照）。
func historyProtectedIndexes(messages []transcript.Message) map[int]bool {
	out := make(map[int]bool)
	for index, message := range messages {
		if message.Role == transcript.RoleUser && isFirstContextMessage(index, message) {
			out[index] = true
		}
	}
	return out
}

// isFirstContextMessage は先頭の <context> つきメッセージ（初回）かどうかを返す。
//
// <context> は初回の user メッセージ先頭に 1 回だけ付く（R-PRM-3）。
// ensureForkContext が先頭の実ユーザー発言だけを置き換えるため、
// 対象は index 0 固定でよい。
func isFirstContextMessage(index int, message transcript.Message) bool {
	return index == 0 && message.Role == transcript.RoleUser &&
		strings.HasPrefix(strings.TrimSpace(message.Content.Text()), "<context>")
}

// historyBodyImmutableIndexes は本文置換・切り詰めができないメッセージを返す。
//
// user メッセージ（実発言・差し込み・注記、いずれもなりすまし防止）と
// 先頭の <context> つき初回メッセージを対象にする。削除は別で判定する
// （historyProtectedIndexes）。
func historyBodyImmutableIndexes(messages []transcript.Message) map[int]bool {
	out := make(map[int]bool)
	for index, message := range messages {
		if message.Role == transcript.RoleUser {
			out[index] = true
		}
	}
	return out
}

// hasImagePart は画像 part を含むかを返す。
func hasImagePart(message transcript.Message) bool {
	for _, part := range message.Content.Parts() {
		if part.Type == "image_url" {
			return true
		}
	}
	return false
}

// unansweredIDs は結果がまだ無いツール呼び出し ID を順に返す。
func unansweredIDs(messages []transcript.Message) []string {
	declared := []string{}
	answered := make(map[string]bool)
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			declared = append(declared, call.ID)
		}
		if message.ToolCallID != "" {
			answered[message.ToolCallID] = true
		}
	}
	var out []string
	for _, id := range declared {
		if !answered[id] {
			out = append(out, id)
		}
	}
	return out
}

// declaredAnswered は呼び出し ID ごとの「結果があるか」を返す。
func declaredAnswered(messages []transcript.Message) map[string]bool {
	answered := make(map[string]bool)
	for _, message := range messages {
		if message.ToolCallID != "" {
			answered[message.ToolCallID] = true
		}
	}
	out := make(map[string]bool)
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			out[call.ID] = answered[call.ID]
		}
	}
	return out
}

// EditHistory は編集開始時点の index を指す操作を原子的に適用する。
//
// 1 操作でも検証に落ちれば履歴は変更しない。先頭の <context> つき初回
// メッセージだけは編集・削除できない。利用者の発言（差し込みを含む）と
// [harness] / [turn N] 注記は削除できるが、本文の置換・切り詰めはできない。
// 結果がまだ無いツール呼び出しを含む assistant メッセージは削除・
// 範囲置換の対象にできない。
// replace_text は tool メッセージには使えない（切り詰めか範囲置換で要約する）。
// 永続化に失敗した場合はベストエフォートで巻き戻し、巻き戻し自体も失敗
// したときだけ「状態不明」と明示して返す。履歴への注記は残さない
// （ツール結果が記録になるため、注記をツール呼び出しの前に挿入しない）。
func (s *Session) EditHistory(ctx context.Context, ops []HistoryEditOp) (HistoryEditResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.syncLocked(ctx); err != nil {
		return HistoryEditResult{}, fmt.Errorf("履歴の同期に失敗しました: %w", err)
	}
	before := make([]transcript.Message, len(s.items))
	copy(before, s.items)
	// 編集前のファイル・ハッシュ・投影状態を退避する（巻き戻し用）。
	beforeData, beforeErr := s.file.Read()
	beforeHash := s.hash
	beforeDirty := s.projectionDirty
	beforePending := append([]pendingMessage(nil), s.pending...)

	edited, result, err := applyHistoryOps(before, ops)
	if err != nil {
		return HistoryEditResult{}, err
	}

	if err := s.persistHistoryEdited(ctx, edited); err != nil {
		if rbErr := s.rollbackHistory(before, beforeData, beforeErr == nil, beforeHash, beforeDirty, beforePending); rbErr != nil {
			return HistoryEditResult{}, fmt.Errorf("履歴編集の同期に失敗し、巻き戻しにも失敗したため状態が不明です。history_inspect で確認してください（同期エラー: %v / 巻き戻しエラー: %v）", err, rbErr)
		}
		return HistoryEditResult{}, fmt.Errorf("履歴編集の同期に失敗しました（編集は巻き戻されました）: %w", err)
	}
	// persistHistoryEdited は外部編集判定を経ないため、s.items は edited と一致する。
	if len(s.items) != len(edited) {
		return HistoryEditResult{Before: result.Before, After: len(s.items)},
			fmt.Errorf("履歴編集が適用されませんでした。history_inspect で履歴を確認し直してください")
	}
	result.After = len(s.items)
	return result, nil
}

// persistHistoryEdited は編集済み transcript をファイル・last-good・投影へ書く
// （syncLocked の外部編集判定を経ない編集専用経路）。
//
// s.items の差し替えだけでは decideSync がメモリ内容を再採用するため、
// 投影が追記モードのまま残る。ここでは明示的に再構築する。
// s.mu 保持下で呼ぶ。失敗時は呼び出し側で rollbackHistory する。
func (s *Session) persistHistoryEdited(ctx context.Context, edited []transcript.Message) error {
	encoded, err := transcript.Marshal(edited)
	if err != nil {
		return err
	}
	hash := transcriptHash(encoded)
	if err := s.file.Write(encoded); err != nil {
		return err
	}
	s.items = edited
	s.hash = hash
	s.pending = nil
	s.projectionDirty = true
	if err := s.file.WriteLastGood(encoded); err != nil {
		return err
	}
	now := time.Now()
	err = db.WithTx(ctx, s.repos.DB, func(tx *sql.Tx) error {
		repos := s.repos.WithTx(tx)
		if err := rebuildProjection(ctx, repos, s.id, edited, now); err != nil {
			return err
		}
		return repos.Sessions.SetTranscriptHash(ctx, s.id, hash, now)
	})
	if err != nil {
		return fmt.Errorf("編集内容の投影に失敗しました: %w", err)
	}
	s.projectionDirty = false
	return nil
}

// rollbackHistory は編集前の状態へベストエフォートで戻す。s.mu 保持下で呼ぶ。
func (s *Session) rollbackHistory(before []transcript.Message, beforeData []byte, hadFile bool, beforeHash string, beforeDirty bool, beforePending []pendingMessage) error {
	s.items = before
	s.pending = beforePending
	s.projectionDirty = true
	if hadFile {
		if err := s.file.Write(beforeData); err != nil {
			return err
		}
		s.hash = beforeHash
	} else {
		s.hash = beforeHash
		// ファイルが無かった状態は作れないため、編集前内容を書き直す。
		encoded, err := transcript.Marshal(before)
		if err != nil {
			return err
		}
		if err := s.file.Write(encoded); err != nil {
			return err
		}
		s.hash = beforeHash
	}
	// 投影を作り直してファイルと揃える。last-good は編集後のままのことがあるため、
	// 編集前内容で書き直して整合させる。
	encoded, err := transcript.Marshal(before)
	if err != nil {
		return err
	}
	if err := s.file.WriteLastGood(encoded); err != nil {
		return err
	}
	if _, err := s.syncLocked(context.Background()); err != nil {
		return err
	}
	s.projectionDirty = beforeDirty
	return nil
}

// applyHistoryOps はコピーに操作を適用し、検証を通す。失敗時は元のまま返す。
func applyHistoryOps(before []transcript.Message, ops []HistoryEditOp) ([]transcript.Message, HistoryEditResult, error) {
	result := HistoryEditResult{Before: len(before)}
	if len(ops) == 0 {
		return nil, result, fmt.Errorf("操作がありません")
	}
	if len(ops) > maxHistoryOps {
		return nil, result, fmt.Errorf("操作は最大 %d 件までです", maxHistoryOps)
	}
	protected := historyProtectedIndexes(before)
	bodyImmutable := historyBodyImmutableIndexes(before)
	// 結果がまだ無い呼び出しを宣言した assistant は、消すとその結果が
	// 後から届いたときに参照先を失うため削除系の対象にできない。
	incomplete := make(map[int]bool)
	unanswered := make(map[string]bool)
	for _, id := range unansweredIDs(before) {
		unanswered[id] = true
	}
	for index, message := range before {
		for _, call := range message.ToolCalls {
			if unanswered[call.ID] {
				incomplete[index] = true
			}
		}
	}

	deleted := make(map[int]bool)
	replacedText := make(map[int]string)
	truncated := make(map[int]int)
	type span struct{ from, to int }
	var spans []span
	spanText := make(map[int]string) // from -> 要約本文
	claimed := make(map[int]bool)

	claim := func(index int) error {
		if claimed[index] {
			return fmt.Errorf("index %d が複数回指定されています", index)
		}
		claimed[index] = true
		return nil
	}
	checkIndex := func(index int) error {
		if index < 0 || index >= len(before) {
			return fmt.Errorf("index %d は範囲外です（0..%d）", index, len(before)-1)
		}
		return nil
	}
	guardDelete := func(index int) error {
		if protected[index] {
			return fmt.Errorf("index %d は先頭の <context> つき初回メッセージのため編集できません", index)
		}
		if incomplete[index] {
			return fmt.Errorf("index %d は結果がまだ無いツール呼び出しを含むため削除できません", index)
		}
		return nil
	}

	for _, op := range ops {
		switch op.Op {
		case "delete":
			if len(op.Indexes) == 0 {
				return nil, result, fmt.Errorf("delete には indexes が必要です")
			}
			if len(op.Indexes) > maxHistoryIndexes {
				return nil, result, fmt.Errorf("delete の indexes は最大 %d 件までです（指定 %d 件）", maxHistoryIndexes, len(op.Indexes))
			}
			for _, index := range op.Indexes {
				if err := checkIndex(index); err != nil {
					return nil, result, err
				}
				if err := guardDelete(index); err != nil {
					return nil, result, err
				}
				if err := claim(index); err != nil {
					return nil, result, err
				}
				deleted[index] = true
			}
		case "replace_text":
			if op.Index == nil {
				return nil, result, fmt.Errorf("replace_text には index が必要です")
			}
			index := *op.Index
			if err := checkIndex(index); err != nil {
				return nil, result, err
			}
			if bodyImmutable[index] {
				return nil, result, fmt.Errorf("index %d は利用者メッセージ（またはシステム注記）のため本文を置換できません", index)
			}
			if before[index].Role == transcript.RoleTool {
				return nil, result, fmt.Errorf("index %d はツール結果のため replace_text できません。truncate か replace_range（要約）を使ってください", index)
			}
			if before[index].Content.IsParts() {
				return nil, result, fmt.Errorf("index %d は画像を含むため本文置換できません", index)
			}
			if strings.TrimSpace(op.Text) == "" {
				return nil, result, fmt.Errorf("index %d の置換本文が空です", index)
			}
			if runeLen(op.Text) > maxHistoryTextRunes {
				return nil, result, fmt.Errorf("index %d の置換本文が長すぎます（上限 %d 文字）", index, maxHistoryTextRunes)
			}
			if err := claim(index); err != nil {
				return nil, result, err
			}
			replacedText[index] = op.Text
		case "truncate":
			if op.Index == nil || op.MaxChars == nil {
				return nil, result, fmt.Errorf("truncate には index と max_chars が必要です")
			}
			index := *op.Index
			if err := checkIndex(index); err != nil {
				return nil, result, err
			}
			if bodyImmutable[index] {
				return nil, result, fmt.Errorf("index %d は利用者メッセージ（またはシステム注記）のため切り詰めできません", index)
			}
			if before[index].Content.IsParts() {
				return nil, result, fmt.Errorf("index %d は画像を含むため切り詰めできません", index)
			}
			if *op.MaxChars < 1 || *op.MaxChars > maxHistoryTruncateChars {
				return nil, result, fmt.Errorf("index %d の max_chars が不正です（1..%d で指定してください）", index, maxHistoryTruncateChars)
			}
			if err := claim(index); err != nil {
				return nil, result, err
			}
			truncated[index] = *op.MaxChars
		case "replace_range":
			if op.From == nil || op.To == nil {
				return nil, result, fmt.Errorf("replace_range には from と to が必要です")
			}
			from, to := *op.From, *op.To
			if from > to {
				return nil, result, fmt.Errorf("replace_range の from(%d) が to(%d) より後です", from, to)
			}
			if err := checkIndex(from); err != nil {
				return nil, result, err
			}
			if err := checkIndex(to); err != nil {
				return nil, result, err
			}
			if to-from+1 > maxHistorySpan {
				return nil, result, fmt.Errorf("replace_range の範囲が広すぎます（上限 %d 件、指定 %d 件）", maxHistorySpan, to-from+1)
			}
			if strings.TrimSpace(op.Text) == "" {
				return nil, result, fmt.Errorf("replace_range の要約本文が空です")
			}
			if runeLen(op.Text) > maxHistoryTextRunes {
				return nil, result, fmt.Errorf("replace_range の要約本文が長すぎます（上限 %d 文字）", maxHistoryTextRunes)
			}
			for index := from; index <= to; index++ {
				if err := guardDelete(index); err != nil {
					return nil, result, err
				}
				if err := claim(index); err != nil {
					return nil, result, err
				}
			}
			spans = append(spans, span{from, to})
			spanText[from] = op.Text
		default:
			return nil, result, fmt.Errorf("未知の操作です: %q", op.Op)
		}
	}

	spanFrom := make(map[int]bool)
	for _, sp := range spans {
		spanFrom[sp.from] = true
	}
	var out []transcript.Message
	for index, message := range before {
		if spanFrom[index] {
			text := spanText[index]
			if !strings.HasPrefix(text, "[harness]") {
				text = "[harness] " + text
			}
			out = append(out, transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent(text)})
			continue
		}
		skip := deleted[index]
		for _, sp := range spans {
			if index > sp.from && index <= sp.to {
				skip = true
			}
		}
		if skip {
			continue
		}
		if text, ok := replacedText[index]; ok {
			message.Content = transcript.TextContent(text)
			result.Replaced++
		}
		if maxChars, ok := truncated[index]; ok {
			text := message.Content.Text()
			if runeLen(text) > maxChars {
				message.Content = transcript.TextContent(string([]rune(text)[:maxChars]) + "\n[…切り詰め: 先頭のみ残しました]")
				result.Truncated++
			}
		}
		out = append(out, message)
	}
	for range spans {
		result.Replaced++
	}
	// Deleted は delete の対象だけを数える。replace_range は Replaced に数える。
	result.Deleted = len(deleted)

	if err := transcript.Validate(out); err != nil {
		return nil, result, fmt.Errorf("編集後の履歴が不正です: %w", err)
	}
	// 対応の完全性: 残った呼び出しの「結果があるか」を変えてはならない。
	beforePair := declaredAnswered(before)
	afterPair := declaredAnswered(out)
	for id, answered := range afterPair {
		if beforeAnswered, ok := beforePair[id]; ok && beforeAnswered != answered {
			return nil, result, fmt.Errorf("編集でツール呼び出しと結果の対応が壊れます（%s）。呼び出しと結果は対で削除するか、範囲に両方を含めてください", id)
		}
		if _, ok := beforePair[id]; !ok {
			return nil, result, fmt.Errorf("編集で新しいツール呼び出しが生じています（%s）", id)
		}
	}

	beforeChars := 0
	for _, message := range before {
		beforeChars += runeLen(message.Content.Text())
	}
	afterChars := 0
	for _, message := range out {
		afterChars += runeLen(message.Content.Text())
	}
	result.SavedChars = beforeChars - afterChars
	result.After = len(out)
	return out, result, nil
}

// runeLen は文字数（ルーン数）を返す。
func runeLen(text string) int { return len([]rune(text)) }

// previewText は先頭 maxHistoryPreviewRunes 文字を 1 行のプレビューにする。
func previewText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > maxHistoryPreviewRunes {
		return string(runes[:maxHistoryPreviewRunes]) + "…"
	}
	return text
}

// AttachImage は data URL 画像を保存し、対象メッセージへ part を足す
// （history_attach_image の土台）。編集前に画像を検証・保存するため、
// 保存に失敗すれば履歴は変わらない。
//
// index が nil のときは直近の assistant メッセージへ足す。指定時は
// assistant でなければならない。文字列 content は text part へ変換する。
func (s *Session) AttachImage(ctx context.Context, index *int, dataURL string, detail string) (int, string, error) {
	var detailValue string
	var target int
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.syncLocked(ctx); err != nil {
			return fmt.Errorf("履歴の同期に失敗しました: %w", err)
		}
		beforeData, _ := s.file.Read()
		beforeHash := s.hash
		beforeDirty := s.projectionDirty
		beforePending := append([]pendingMessage(nil), s.pending...)
		before := make([]transcript.Message, len(s.items))
		copy(before, s.items)

		if index == nil {
			target = -1
			for i, b := range slices.Backward(before) {
				if b.Role == transcript.RoleAssistant {
					target = i
					break
				}
			}
			if target < 0 {
				return fmt.Errorf("画像を足す assistant メッセージが履歴にありません")
			}
		} else {
			target = *index
			if target < 0 || target >= len(before) {
				return fmt.Errorf("index %d は範囲外です（0..%d）", target, len(before)-1)
			}
			if before[target].Role != transcript.RoleAssistant {
				return fmt.Errorf("index %d は assistant ではありません（role=%s）", target, before[target].Role)
			}
		}
		detailValue = strings.TrimSpace(detail)

		// 保存前に検証する（失敗時は履歴無変更）。
		intake := attachment.NewIntake(filepath.Join(s.dir, attachment.DirectoryName), s.maxAttachmentBytes)
		budget := attachment.NewPixelBudget()
		id, err := s.storeDataURLImage(ctx, intake, budget, &transcript.ImageURL{URL: dataURL, Detail: detailValue})
		if err != nil {
			if reason, rejected := attachment.Message(err); rejected {
				return fmt.Errorf("画像を取り込めませんでした（%s）", reason)
			}
			return fmt.Errorf("画像の保存に失敗しました: %w", err)
		}

		// コピーへ part を足して検証する。
		edited := make([]transcript.Message, len(before))
		copy(edited, before)
		message := edited[target]
		part := transcript.Part{
			Type:     "image_url",
			ImageURL: &transcript.ImageURL{URL: transcript.AttachmentScheme + id, Detail: detailValue},
		}
		if message.Content.IsParts() {
			parts := append(message.Content.Parts(), part)
			message.Content = transcript.PartsContent(parts...)
		} else if text := message.Content.Text(); strings.TrimSpace(text) == "" && len(message.ToolCalls) > 0 {
			message.Content = transcript.PartsContent(part)
		} else {
			message.Content = transcript.PartsContent(
				transcript.Part{Type: "text", Text: text},
				part,
			)
		}
		edited[target] = message
		if err := transcript.Validate(edited); err != nil {
			return fmt.Errorf("編集後の履歴が不正です: %w", err)
		}

		if err := s.persistHistoryEdited(ctx, edited); err != nil {
			if rbErr := s.rollbackHistory(before, beforeData, beforeData != nil, beforeHash, beforeDirty, beforePending); rbErr != nil {
				return fmt.Errorf("画像追加の同期に失敗し、巻き戻しにも失敗したため状態が不明です。history_inspect で確認してください（同期エラー: %v / 巻き戻しエラー: %v）", err, rbErr)
			}
			return fmt.Errorf("画像追加の同期に失敗しました（変更は巻き戻されました）: %w", err)
		}
		if len(s.items) != len(edited) {
			return fmt.Errorf("画像追加が適用されませんでした。history_inspect で履歴を確認し直してください")
		}
		return nil
	}(); err != nil {
		return 0, "", err
	}
	return target, detailValue, nil
}
