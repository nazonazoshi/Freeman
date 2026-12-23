package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"freeman/internal/db"
)

// 冪等行のステータス（§5.5）。
const (
	// IdempotencyPending は受付済みで処理中。
	IdempotencyPending = "pending"
	// IdempotencySessionCreated はセッション作成済みでターン開始待ち（再送時はターン開始だけ再試行する）。
	IdempotencySessionCreated = "session_created"
	// IdempotencyDone は完了。保存済み結果を再送で返す。
	IdempotencyDone = "done"
)

// Idempotency は api_idempotency テーブルの 1 行。
type Idempotency struct {
	Scope       string
	Key         string
	RequestHash string
	SessionID   *string
	TurnID      *string
	FollowupID  *string
	Status      string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// IdempotencyRows は api_idempotency への読み書きを担う（§5.5）。
type IdempotencyRows struct {
	db Execer
}

// Begin は (scope, key) を pending で確保する。
//
// 既存行があればそれを返し、作成したら created=true を返す。期限切れの行は
// 削除してから確保し直す（同じキーの再試行を許す）。
func (r *IdempotencyRows) Begin(ctx context.Context, row Idempotency) (Idempotency, bool, error) {
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO api_idempotency (scope, key, request_hash, status, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(scope, key) DO NOTHING`,
		row.Scope, row.Key, row.RequestHash, IdempotencyPending,
		db.FormatTime(row.CreatedAt), db.FormatTime(row.ExpiresAt))
	if err != nil {
		return Idempotency{}, false, fmt.Errorf("冪等キーの確保に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Idempotency{}, false, fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	if affected == 1 {
		row.Status = IdempotencyPending
		return row, true, nil
	}
	existing, err := r.Get(ctx, row.Scope, row.Key)
	if err != nil {
		return Idempotency{}, false, err
	}
	if !existing.ExpiresAt.After(row.CreatedAt) {
		// 期限切れ: 行を置き換えて、同じキーでの再試行を許す。
		if err := r.Delete(ctx, row.Scope, row.Key); err != nil {
			return Idempotency{}, false, err
		}
		return r.Begin(ctx, row)
	}
	return existing, false, nil
}

// Get は (scope, key) の行を返す。無ければ ErrNotFound。
func (r *IdempotencyRows) Get(ctx context.Context, scope, key string) (Idempotency, error) {
	var row Idempotency
	var sessionID, turnID, followupID sql.NullString
	var createdAt, expiresAt string
	err := r.db.QueryRowContext(ctx,
		`SELECT scope, key, request_hash, session_id, turn_id, followup_id, status, created_at, expires_at
		 FROM api_idempotency WHERE scope = ? AND key = ?`, scope, key).
		Scan(&row.Scope, &row.Key, &row.RequestHash, &sessionID, &turnID, &followupID,
			&row.Status, &createdAt, &expiresAt)
	if err != nil {
		return Idempotency{}, scanError(err)
	}
	row.SessionID = stringPtr(sessionID)
	row.TurnID = stringPtr(turnID)
	row.FollowupID = stringPtr(followupID)
	if row.CreatedAt, err = db.ParseTime(createdAt); err != nil {
		return Idempotency{}, err
	}
	if row.ExpiresAt, err = db.ParseTime(expiresAt); err != nil {
		return Idempotency{}, err
	}
	return row, nil
}

// Complete は結果 ID とステータスを書く。
func (r *IdempotencyRows) Complete(ctx context.Context, row Idempotency) error {
	return execUpdate(ctx, r.db, "冪等キー",
		`UPDATE api_idempotency
		 SET status = ?, session_id = ?, turn_id = ?, followup_id = ?
		 WHERE scope = ? AND key = ?`,
		row.Status, value(row.SessionID), value(row.TurnID), value(row.FollowupID),
		row.Scope, row.Key)
}

// Fail は失敗した実行の経路を書く。ただし既に done の行（同時再送の別リクエストが
// 確定させた結果）は上書きしない。上書きすると保存済みの turn_id が消え、
// 後の再送でターンが二重に作られるため。
//
// sessionID が非 nil ならセッション作成済みなので session_created として残し、
// 再送でターン開始を再試行させる（§5.5）。nil なら行を消して再試行を許す。
func (r *IdempotencyRows) Fail(ctx context.Context, scope, key, sessionID string, hasSession bool) error {
	if hasSession {
		// done の行は対象外なので、0 件更新は正常（エラーにしない）。
		if _, err := r.db.ExecContext(ctx,
			`UPDATE api_idempotency
			 SET status = ?, session_id = ?
			 WHERE scope = ? AND key = ? AND status <> ?`,
			IdempotencySessionCreated, sessionID, scope, key, IdempotencyDone); err != nil {
			return fmt.Errorf("冪等キーの更新に失敗しました: %w", err)
		}
		return nil
	}
	if _, err := r.db.ExecContext(ctx,
		"DELETE FROM api_idempotency WHERE scope = ? AND key = ? AND status <> ?",
		scope, key, IdempotencyDone); err != nil {
		return fmt.Errorf("冪等キーの削除に失敗しました: %w", err)
	}
	return nil
}

// Delete は行を消す。無ければ ErrNotFound。
func (r *IdempotencyRows) Delete(ctx context.Context, scope, key string) error {
	return execUpdate(ctx, r.db, "冪等キー",
		"DELETE FROM api_idempotency WHERE scope = ? AND key = ?", scope, key)
}

// DeleteExpired は期限切れの行を消し、削除件数を返す（保守用）。
func (r *IdempotencyRows) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		"DELETE FROM api_idempotency WHERE expires_at <= ?", db.FormatTime(now))
	if err != nil {
		return 0, fmt.Errorf("期限切れ冪等キーの削除に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("削除件数の取得に失敗しました: %w", err)
	}
	return affected, nil
}
