package session

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// messageRow は transcript の 1 項目を messages の行へ変換する。
// content 列にはテキストを、part 配列とツール呼び出しは JSON 列に保存する。
func messageRow(
	message transcript.Message, sessionID string, seq int, turnID string, now time.Time,
) (repository.Message, error) {
	row := repository.Message{
		SessionID: sessionID,
		Seq:       seq,
		Role:      message.Role,
		Content:   message.Content.Text(),
		CreatedAt: now,
	}
	if turnID != "" {
		row.TurnID = &turnID
	}
	if message.ToolCallID != "" {
		row.ToolCallID = &message.ToolCallID
	}
	if message.DurationMS != nil {
		row.DurationMS = message.DurationMS
	}
	if message.StartedAt != nil {
		row.StartedAt = message.StartedAt
	}
	if message.EndedAt != nil {
		row.EndedAt = message.EndedAt
	}
	if message.Content.IsParts() {
		encoded, err := json.Marshal(message.Content.Parts())
		if err != nil {
			return repository.Message{}, fmt.Errorf("content part の JSON 変換に失敗しました: %w", err)
		}
		value := string(encoded)
		row.PartsJSON = &value
	}
	if len(message.ToolCalls) > 0 {
		encoded, err := json.Marshal(message.ToolCalls)
		if err != nil {
			return repository.Message{}, fmt.Errorf("ツール呼び出しの JSON 変換に失敗しました: %w", err)
		}
		value := string(encoded)
		row.ToolCallsJSON = &value
	}
	return row, nil
}

// rebuildProjection は messages を全削除して transcript の配列順に再挿入する（R-SES-3）。
//
// 実行中ターンの部分保存は transcript に行を持たないため、全削除の前に退避して投影の後へ戻す。
// 戻さないと、会話画面の再読込が同時に走っただけで部分保存が表示から消える（R-SES-4）。
// ただし部分保存の seq は編集前の transcript 位置なので、編集で件数が減ると投影と
// 衝突する恐れがある。末尾に付け直す前に turn を特定し直して位置を補正する。
// ターン境界は [turn N] / [harness] 以外の user メッセージだけを数える（A34）。
// 既存 turns の利用量は保持し、境界に対応する行が無ければ done で作る。
func rebuildProjection(
	ctx context.Context, repos *repository.Repos, sessionID string, messages []transcript.Message, now time.Time,
) error {
	existing, err := repos.Turns.ListBySession(ctx, sessionID)
	if err != nil {
		return err
	}
	turnBySeq := make(map[int]*repository.Turn, len(existing))
	for i := range existing {
		turnBySeq[existing[i].Seq] = &existing[i]
	}

	// 部分保存は duration_ms 目印（partialMarker）付きの行だけに絞る。
	// 目印なしに「末尾の assistant」と推定すると、確定済みの本文のみ行まで
	// 拾って複製してしまう。旧形式（目印なし）は退避しない。
	partialsAll, err := repos.Messages.ListRunningPartials(ctx, sessionID, 0)
	if err != nil {
		return err
	}
	var partials []repository.Message
	for _, row := range partialsAll {
		if row.DurationMS != nil && *row.DurationMS == partialMarker {
			partials = append(partials, row)
		}
	}
	if err != nil {
		return err
	}
	if err := repos.Messages.DeleteBySession(ctx, sessionID); err != nil {
		return err
	}

	boundaries := realUserBoundaries(messages)
	turnIDs := make([]string, len(boundaries))
	for index, messageIndex := range boundaries {
		seq := index + 1
		userText := messages[messageIndex].Content.Text()
		if turn, ok := turnBySeq[seq]; ok {
			if turn.UserText != userText {
				if err := repos.Turns.SetUserText(ctx, turn.ID, userText); err != nil {
					return err
				}
			}
			turnIDs[index] = turn.ID
			continue
		}
		id, err := newTurnID()
		if err != nil {
			return err
		}
		turn := repository.Turn{
			ID:        id,
			SessionID: sessionID,
			Seq:       seq,
			UserText:  userText,
			Status:    repository.TurnDone,
			CostKnown: true,
			StartedAt: now,
		}
		if err := repos.Turns.Create(ctx, turn); err != nil {
			return err
		}
		turnBySeq[seq] = &turn
		turnIDs[index] = id
	}

	boundary := 0
	currentTurnID := ""
	for seq, message := range messages {
		if boundary < len(boundaries) && boundaries[boundary] == seq {
			currentTurnID = turnIDs[boundary]
			boundary++
		}
		row, err := messageRow(message, sessionID, seq, currentTurnID, now)
		if err != nil {
			return err
		}
		messageID, err := repos.Messages.Create(ctx, row)
		if err != nil {
			return err
		}
		if err := linkAttachments(ctx, repos, sessionID, message, messageID); err != nil {
			return err
		}
	}
	// 退避した部分保存を補正して戻す。確定時は同じ位置を Upsert が置き換える。
	// 編集で件数が変わると旧 seq はずれるため、turn の新しい末尾位置へ付け直す。
	// turn が編集で消えていれば部分保存も復元しない。
	nextSeq := len(messages)
	turnEndByID := make(map[string]int, len(boundaries))
	for i := range boundaries {
		end := len(messages)
		if i+1 < len(boundaries) {
			end = boundaries[i+1]
		}
		turnEndByID[turnIDs[i]] = end
	}
	for _, partial := range partials {
		if partial.TurnID == nil {
			continue
		}
		end, ok := turnEndByID[*partial.TurnID]
		if !ok {
			continue
		}
		// 部分保存は投影の末尾にだけ置く。turn の途中へ入れると seq がずれるため、
		// 必ず len(messages) 以降に付け直す。
		_ = end
		seq := nextSeq
		partial.Seq = seq
		nextSeq = seq + 1
		if _, err := repos.Messages.Upsert(ctx, partial); err != nil {
			return err
		}
	}
	return nil
}

// realUserBoundaries は実ユーザー入力のインデックスを返す。
// 本文が [turn N] / [harness] で始まる user メッセージはターン境界に数えない。
func realUserBoundaries(messages []transcript.Message) []int {
	boundaries := make([]int, 0, len(messages))
	for index, message := range messages {
		if message.Role != transcript.RoleUser || transcript.IsNote(message) {
			continue
		}
		boundaries = append(boundaries, index)
	}
	return boundaries
}
