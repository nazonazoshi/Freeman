package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/repository"
)

// IdempotencyTTL は冪等キーの保持期間（§4.9）。
const IdempotencyTTL = 24 * time.Hour

// idempotencyPendingWait は pending 行を再読する合計待ち時間と間隔（§5.5）。
const (
	idempotencyPendingWait     = 2 * time.Second
	idempotencyPendingInterval = 100 * time.Millisecond
)

// 冪等キー関連のエラー。code は handler 側で errors.AsType により取り出す。
var (
	// ErrIdempotencyConflict は同じキーで本文が異なる再送（409）。
	ErrIdempotencyConflict = newIdempotencyError("idempotency_conflict",
		"同じ Idempotency-Key で異なる内容が送信されました。")
	// ErrIdempotencyPending は同じキーの処理が進行中で結果がまだ確定していない（409）。
	ErrIdempotencyPending = newIdempotencyError("session_busy",
		"同じ Idempotency-Key の処理が進行中です。しばらくしてから再試行してください。")
)

// IdempotencyError は冪等キーのエラーに API の機械可読コード（§4.10）を添える。
type IdempotencyError struct {
	err  *apperr.Error
	code string
}

// Error は利用者向けの文言を返す。
func (e *IdempotencyError) Error() string { return e.err.Error() }

// StatusCode は 409 を返す。
func (e *IdempotencyError) StatusCode() int { return e.err.StatusCode() }

// newIdempotencyError は 409 の冪等キーエラーを作る。
func newIdempotencyError(code, message string) *IdempotencyError {
	return &IdempotencyError{err: apperr.New(apperr.KindConflict, message, nil), code: code}
}

// Code は API の機械可読コードを返す。
func (e *IdempotencyError) Code() string { return e.code }

// IdempotentRun は冪等実行の本体。existing は同じキーの既存行（新規確保なら nil）。
// 戻り値の Record には確定した結果 ID とステータスを入れる。
type IdempotentRun func(ctx context.Context, existing *repository.Idempotency) (repository.Idempotency, error)

// DoIdempotent は key 付きの操作を冪等に実行する（§5.5）。
//
// key が空ならそのまま run を呼ぶ。同じキー・同じ本文の再送は run を呼ばずに保存結果を返す
// （replayed=true）。同じキーで本文が違えば ErrIdempotencyConflict、処理中なら短時間待って
// 再読し、それでも pending なら ErrIdempotencyPending を返す。
//
// run が失敗したときは行を消して同じキーでの再試行を許す。ただし run が SessionID 入りの
// 行を返した場合（セッション作成成功・ターン開始失敗）は session_created として残し、
// 再送ではセッションを作らずターン開始だけを再試行させる（§4.4 / §5.5）。
func (s *Service) DoIdempotent(
	ctx context.Context, scope, key, requestHash string, idRun IdempotentRun,
) (repository.Idempotency, bool, error) {
	if strings.TrimSpace(key) == "" {
		record, err := idRun(ctx, nil)
		return record, false, err
	}
	now := time.Now()
	row, created, err := s.repos.Idempotency.Begin(ctx, repository.Idempotency{
		Scope:       scope,
		Key:         key,
		RequestHash: requestHash,
		CreatedAt:   now,
		ExpiresAt:   now.Add(IdempotencyTTL),
	})
	if err != nil {
		return repository.Idempotency{}, false, err
	}
	existing := (*repository.Idempotency)(nil)
	if !created {
		switch {
		case row.RequestHash != requestHash:
			return repository.Idempotency{}, false, ErrIdempotencyConflict
		case row.Status == repository.IdempotencyDone:
			return row, true, nil
		case row.Status == repository.IdempotencyPending:
			row, err = s.waitIdempotency(ctx, scope, key)
			if err != nil {
				return repository.Idempotency{}, false, err
			}
			if row.Status == repository.IdempotencyDone {
				return row, true, nil
			}
			existing = &row
		default:
			// session_created: セッション作成は済んでいるのでターン開始だけを再試行する。
			existing = &row
		}
	}

	record, runErr := idRun(ctx, existing)
	record.Scope, record.Key = scope, key
	if runErr != nil {
		// セッションだけ作れた場合は session_created を残し、再送でターン開始を再試行させる。
		// 既に done の行は同時再送の結果なので上書きしない（repository.Fail 側で判定）。
		sessionID := ""
		if record.SessionID != nil {
			sessionID = *record.SessionID
		}
		if failErr := s.repos.Idempotency.Fail(ctx, scope, key, sessionID, record.SessionID != nil); failErr != nil {
			return record, false, runErr
		}
		return record, false, runErr
	}
	if record.Status == "" {
		record.Status = repository.IdempotencyDone
	}
	if completeErr := s.repos.Idempotency.Complete(ctx, record); completeErr != nil {
		return repository.Idempotency{}, false, completeErr
	}
	return record, false, nil
}

// waitIdempotency は pending 行の確定を短時間待つ。done / session_created になれば行を返し、
// 変わらなければ ErrIdempotencyPending を返す。待機中に行が消えた場合も pending 扱いにする。
func (s *Service) waitIdempotency(ctx context.Context, scope, key string) (repository.Idempotency, error) {
	deadline := time.Now().Add(idempotencyPendingWait)
	timer := time.NewTimer(idempotencyPendingInterval)
	defer timer.Stop()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return repository.Idempotency{}, ctx.Err()
		case <-timer.C:
		}
		latest, err := s.repos.Idempotency.Get(ctx, scope, key)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return repository.Idempotency{}, ErrIdempotencyPending
			}
			return repository.Idempotency{}, err
		}
		if latest.Status != repository.IdempotencyPending {
			return latest, nil
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idempotencyPendingInterval)
	}
	return repository.Idempotency{}, ErrIdempotencyPending
}

// RequestHash は冪等キーの本文ハッシュを作る（生 JSON でなく意味的フィールドから）。
func RequestHash(fields ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:])
}
