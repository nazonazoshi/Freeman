package session

import (
	"context"
	"time"

	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// partialMarker は部分保存行を見分けるための目印（duration_ms 列）。
//
// transcript 由来の assistant 行には duration_ms が入らないため、
// 投影再構築時に確定済み行と区別できる。旧形式の部分保存（目印なし）は
// 「投影末尾の assistant 行」という推定で扱う（rebuildProjection 参照）。
const partialMarker int64 = -1

// SaveAssistantPartial は実行中のアシスタント本文を messages へ部分保存する（R-SES-4）。
//
// 保存先は DB の投影だけで、transcript.json には書かない。確定時は Sync が同じ位置の
// 行を確定内容で置き換えるため、部分保存の行が残ることはない。未確定のまま中断した
// 場合は、その時点までの本文が再読込時の表示に残る。
func (s *Session) SaveAssistantPartial(ctx context.Context, turnID, text string) error {
	s.mu.Lock()
	seq := len(s.items) + len(s.pending)
	s.mu.Unlock()

	marker := partialMarker
	row := repository.Message{
		SessionID:  s.id,
		TurnID:     &turnID,
		Seq:        seq,
		Role:       transcript.RoleAssistant,
		Content:    text,
		DurationMS: &marker,
		CreatedAt:  time.Now(),
	}
	if _, err := s.repos.Messages.Upsert(ctx, row); err != nil {
		return err
	}
	return nil
}
