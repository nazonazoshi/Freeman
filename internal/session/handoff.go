package session

import (
	"context"
	"fmt"
	"strings"

	"freeman/internal/transcript"
)

// 引き継ぎ内容の切り出し（session_new の fork/run 用）。
//
// 実行中ターンでは末尾が未回答のツール呼び出しで終わるため、
// 「全呼び出しに回答がある最大の切断点（balanced cut）」までで丸める。
// 開始側は実ユーザーの境界まで進める。範囲指定で空になる場合はエラーにする。

// balancedEnd は [0, end) の中から未回答の tool_calls が残らない最大の end を返す。
//
// [0,end) 内の回答を集め、末尾から降ろして未回答の宣言を含む位置まで後退するだけの単純な走査。
func balancedEnd(messages []transcript.Message, end int) int {
	if end > len(messages) {
		end = len(messages)
	}
	if end < 0 {
		end = 0
	}
	for end > 0 {
		declared := make(map[string]bool)
		answered := make(map[string]bool)
		for _, message := range messages[:end] {
			for _, call := range message.ToolCalls {
				declared[call.ID] = true
			}
			if message.ToolCallID != "" {
				answered[message.ToolCallID] = true
			}
		}
		ok := true
		for id := range declared {
			if !answered[id] {
				ok = false
				break
			}
		}
		if ok {
			return end
		}
		end--
	}
	return 0
}

// handoffMessages は同期済み履歴から引き継ぎ内容を取り出す土台。
func handoffMessages(ctx context.Context, current *Session) ([]transcript.Message, error) {
	if _, err := current.Sync(ctx); err != nil {
		return nil, fmt.Errorf("履歴の同期に失敗しました: %w", err)
	}
	return current.Messages(), nil
}

// SummarySourceMessages は要約対象となる全会話履歴を balanced cut まで返す。
func SummarySourceMessages(ctx context.Context, current *Session) ([]transcript.Message, error) {
	messages, err := handoffMessages(ctx, current)
	if err != nil {
		return nil, err
	}
	end := balancedEnd(messages, len(messages))
	if end == 0 {
		return nil, nil
	}
	out := cloneMessages(messages[:end])
	if err := transcript.Validate(out); err != nil {
		return nil, fmt.Errorf("要約対象の履歴が不正です: %w", err)
	}
	return out, nil
}

// RangeHandoffMessages は [from,to] を実ユーザー境界と balanced cut で丸めて引き継ぐ。
// 採用した範囲（元の index）を返す。
func RangeHandoffMessages(ctx context.Context, current *Session, from, to int) ([]transcript.Message, int, int, error) {
	messages, err := handoffMessages(ctx, current)
	if err != nil {
		return nil, -1, -1, err
	}
	if len(messages) == 0 {
		return nil, -1, -1, fmt.Errorf("履歴が空です")
	}
	if from < 0 || to >= len(messages) || from > to {
		return nil, -1, -1, fmt.Errorf("範囲 %d..%d が不正です（履歴は 0..%d です）", from, to, len(messages)-1)
	}
	// 開始側: 次の実ユーザー境界まで進める。
	lo := from
	for lo <= to && (messages[lo].Role != transcript.RoleUser || transcript.IsNote(messages[lo])) {
		lo++
	}
	if lo > to {
		return nil, -1, -1, fmt.Errorf("範囲 %d..%d の中に実ユーザーの発言がありません。範囲を広げてください", from, to)
	}
	// 終端側: スライスに対して balanced cut を計算する。
	slice := messages[lo : to+1]
	endLocal := balancedEnd(slice, len(slice))
	if endLocal == 0 {
		return nil, -1, -1, fmt.Errorf("範囲 %d..%d をツール呼び出しの境界まで丸めると空になります。範囲を広げてください", from, to)
	}
	out := cloneMessages(slice[:endLocal])
	if err := transcript.Validate(out); err != nil {
		return nil, -1, -1, fmt.Errorf("引き継ぎ履歴が不正です: %w", err)
	}
	return out, lo, lo + endLocal - 1, nil
}

// MaxHandoffSummaryRunes は引き継ぎ要約の上限（文字数）。
const MaxHandoffSummaryRunes = 20000

// SummaryHandoffMessages は引き継ぎ要約ノート 1 件だけの初期メッセージを返す。
// 親の生の履歴はコピーしない。
func SummaryHandoffMessages(summary string) ([]transcript.Message, error) {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil, fmt.Errorf("引き継ぎ要約が空です")
	}
	if len([]rune(summary)) > MaxHandoffSummaryRunes {
		return nil, fmt.Errorf("引き継ぎ要約が長すぎます（上限 %d 文字）", MaxHandoffSummaryRunes)
	}
	out := []transcript.Message{{
		Role:    transcript.RoleUser,
		Content: transcript.TextContent(transcript.HandoffSummaryPrefix + summary),
	}}
	if err := transcript.Validate(out); err != nil {
		return nil, fmt.Errorf("引き継ぎ履歴が不正です: %w", err)
	}
	return out, nil
}
