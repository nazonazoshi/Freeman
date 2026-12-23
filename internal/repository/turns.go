package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"freeman/internal/db"
)

// turnColumns は SELECT する列。
const turnColumns = `id, session_id, seq, user_text, status, error,
	prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens,
	context_tokens, context_window, last_prompt_tokens, last_cached_tokens, cost_usd, cost_known, started_at, ended_at`

// TurnStatus は turns.status の値（R-SES-12）。
type TurnStatus string

const (
	// TurnRunning は実行中のターン。
	TurnRunning TurnStatus = "running"
	// TurnReplied は通常応答で完了したターン。
	TurnReplied TurnStatus = "replied"
	// TurnDone は互換のための正常完了。初期版は使わない。
	TurnDone TurnStatus = "done"
	// TurnError は異常終了・中断したターン。
	TurnError TurnStatus = "error"
	// TurnStoppedMaxDuration は実行時間上限で停止したターン。
	TurnStoppedMaxDuration TurnStatus = "stopped_max_duration"
	// TurnStoppedMaxCost はコスト上限で停止したターン。
	TurnStoppedMaxCost TurnStatus = "stopped_max_cost"
)

// Valid は既知のステータスかを返す。
func (s TurnStatus) Valid() bool {
	switch s {
	case TurnRunning, TurnReplied, TurnDone, TurnError, TurnStoppedMaxDuration, TurnStoppedMaxCost:
		return true
	default:
		return false
	}
}

// Turn は turns テーブルの 1 行。
type Turn struct {
	ID               string
	SessionID        string
	Seq              int
	UserText         string
	Status           TurnStatus
	Error            *string
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CacheWriteTokens int
	// ContextTokens は最後のモデル呼び出しの prompt_tokens + completion_tokens。
	// prompt_tokens はターン全体の合算なので、文脈サイズはこちらを使う（R-STS-4）。
	ContextTokens int
	// ContextWindow はターン実行時のモデルの文脈長。不明なら 0。
	ContextWindow int
	// LastPromptTokens と LastCachedTokens は最後のモデル呼び出しの入力と
	// キャッシュ読取。フッターのヒット率（cached / prompt）にだけ使う。
	LastPromptTokens int
	LastCachedTokens int
	CostUSD          *float64
	CostKnown        bool
	StartedAt        time.Time
	EndedAt          *time.Time
}

// TurnFinish はターン確定時に書き込む値。
type TurnFinish struct {
	Status           TurnStatus
	Error            *string
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CacheWriteTokens int
	ContextTokens    int
	ContextWindow    int
	LastPromptTokens int
	LastCachedTokens int
	CostUSD          *float64
	CostKnown        bool
	EndedAt          time.Time
}

// Turns は turns テーブルへの読み書きを担う。
type Turns struct {
	db Execer
}

// Create はターンを 1 行挿入する。
func (r *Turns) Create(ctx context.Context, in Turn) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO turns (id, session_id, seq, user_text, status, error,
		                    prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens,
		                    context_tokens, context_window, last_prompt_tokens, last_cached_tokens, cost_usd, cost_known, started_at, ended_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.SessionID, in.Seq, in.UserText, string(in.Status), value(in.Error),
		in.PromptTokens, in.CompletionTokens, in.CachedTokens, in.CacheWriteTokens,
		in.ContextTokens, in.ContextWindow, in.LastPromptTokens, in.LastCachedTokens, value(in.CostUSD), boolToInt(in.CostKnown),
		db.FormatTime(in.StartedAt), formatTimePtr(in.EndedAt))
	if err != nil {
		return fmt.Errorf("ターンの作成に失敗しました: %w", err)
	}
	return nil
}

// Get はターンを 1 件返す。存在しなければ ErrNotFound。
func (r *Turns) Get(ctx context.Context, id string) (*Turn, error) {
	turn, err := scanTurn(r.db.QueryRowContext(ctx,
		"SELECT "+turnColumns+" FROM turns WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	return &turn, nil
}

// GetBySeq はセッション内のターン番号で 1 件返す。存在しなければ ErrNotFound。
func (r *Turns) GetBySeq(ctx context.Context, sessionID string, seq int) (*Turn, error) {
	turn, err := scanTurn(r.db.QueryRowContext(ctx,
		"SELECT "+turnColumns+" FROM turns WHERE session_id = ? AND seq = ?", sessionID, seq))
	if err != nil {
		return nil, err
	}
	return &turn, nil
}

// ListBySession はセッションのターンをターン番号順に返す。
func (r *Turns) ListBySession(ctx context.Context, sessionID string) ([]Turn, error) {
	return queryAll(ctx, r.db, "ターン",
		"SELECT "+turnColumns+" FROM turns WHERE session_id = ? ORDER BY seq", []any{sessionID}, 0, scanTurn)
}

// ListByStatus は指定ステータスのターンを返す。起動時の中断確定に使う。
func (r *Turns) ListByStatus(ctx context.Context, status TurnStatus) ([]Turn, error) {
	return queryAll(ctx, r.db, "ターン",
		"SELECT "+turnColumns+" FROM turns WHERE status = ? ORDER BY session_id, seq",
		[]any{string(status)}, 0, scanTurn)
}

// NextSeq はセッション内の次のターン番号を返す。
func (r *Turns) NextSeq(ctx context.Context, sessionID string) (int, error) {
	var seq int
	err := r.db.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(seq), 0) + 1 FROM turns WHERE session_id = ?", sessionID).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("ターン番号の取得に失敗しました: %w", err)
	}
	return seq, nil
}

// SessionCost はターンの並びからセッション累計コストと判明有無を返す（フッター表示の正規の集計）。
//
// コスト不明でも消費トークンが 0 のターン（モデル応答を得ずに失敗・中断したターン）は
// コスト 0 として無視する。消費のある不明ターンが 1 つでもあれば累計は不明になる。
func SessionCost(turns []Turn) (cost float64, known bool) {
	known = true
	for _, turn := range turns {
		if !turn.CostKnown || turn.CostUSD == nil {
			if turn.PromptTokens == 0 && turn.CompletionTokens == 0 && turn.CachedTokens == 0 && turn.CacheWriteTokens == 0 {
				continue
			}
			known = false
			continue
		}
		cost += *turn.CostUSD
	}
	return cost, known
}

// Finish はターンを確定する。利用量と終了日時を同時に書き込む。
func (r *Turns) Finish(ctx context.Context, id string, in TurnFinish) error {
	return execUpdate(ctx, r.db, "ターン",
		`UPDATE turns SET status = ?, error = ?, prompt_tokens = ?, completion_tokens = ?,
		                  cached_tokens = ?, cache_write_tokens = ?, context_tokens = ?, context_window = ?,
		                  last_prompt_tokens = ?, last_cached_tokens = ?,
		                  cost_usd = ?, cost_known = ?, ended_at = ?
		 WHERE id = ?`,
		string(in.Status), value(in.Error), in.PromptTokens, in.CompletionTokens,
		in.CachedTokens, in.CacheWriteTokens, in.ContextTokens, in.ContextWindow,
		in.LastPromptTokens, in.LastCachedTokens,
		value(in.CostUSD), boolToInt(in.CostKnown), db.FormatTime(in.EndedAt), id)
}

// FinishIfRunning は running のターンだけを確定し、書き換えた場合に true を返す。
// 既に確定済みのターンは上書きしないため false を返す（transcript 同期を迂回する
// フォールバック確定で使う）。
func (r *Turns) FinishIfRunning(ctx context.Context, id string, in TurnFinish) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE turns SET status = ?, error = ?, prompt_tokens = ?, completion_tokens = ?,
		                  cached_tokens = ?, cache_write_tokens = ?, context_tokens = ?, context_window = ?,
		                  last_prompt_tokens = ?, last_cached_tokens = ?,
		                  cost_usd = ?, cost_known = ?, ended_at = ?
		 WHERE id = ? AND status = ?`,
		string(in.Status), value(in.Error), in.PromptTokens, in.CompletionTokens,
		in.CachedTokens, in.CacheWriteTokens, in.ContextTokens, in.ContextWindow,
		in.LastPromptTokens, in.LastCachedTokens,
		value(in.CostUSD), boolToInt(in.CostKnown), db.FormatTime(in.EndedAt), id, string(TurnRunning))
	if err != nil {
		return false, fmt.Errorf("ターンの確定に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	return affected > 0, nil
}

// SetUserText はターンのユーザー本文を更新する。transcript 再構築時に使う。
func (r *Turns) SetUserText(ctx context.Context, id, userText string) error {
	return execUpdate(ctx, r.db, "ターンの本文",
		"UPDATE turns SET user_text = ? WHERE id = ?", userText, id)
}

// scanTurn は 1 行を Turn へ変換する。
func scanTurn(row scanner) (Turn, error) {
	var (
		turn      Turn
		status    string
		errorMsg  sql.NullString
		cost      sql.NullFloat64
		costKnown int
		startedAt string
		endedAt   sql.NullString
	)
	if err := row.Scan(&turn.ID, &turn.SessionID, &turn.Seq, &turn.UserText, &status, &errorMsg,
		&turn.PromptTokens, &turn.CompletionTokens, &turn.CachedTokens, &turn.CacheWriteTokens,
		&turn.ContextTokens, &turn.ContextWindow, &turn.LastPromptTokens, &turn.LastCachedTokens, &cost, &costKnown, &startedAt, &endedAt); err != nil {
		return Turn{}, scanError(err)
	}
	turn.Status = TurnStatus(status)
	if !turn.Status.Valid() {
		return Turn{}, fmt.Errorf("ターンのステータスが不正です: %q", status)
	}
	turn.Error = stringPtr(errorMsg)
	turn.CostUSD = floatPtr(cost)
	turn.CostKnown = costKnown != 0
	var err error
	if turn.StartedAt, err = db.ParseTime(startedAt); err != nil {
		return Turn{}, err
	}
	if endedAt.Valid {
		parsed, err := db.ParseTime(endedAt.String)
		if err != nil {
			return Turn{}, err
		}
		turn.EndedAt = &parsed
	}
	return turn, nil
}

// boolToInt は bool を SQLite の INTEGER へ変換する。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
