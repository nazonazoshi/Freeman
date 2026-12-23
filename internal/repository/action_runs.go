package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"freeman/internal/db"
)

// アクション実行の状態。
const (
	ActionRunRunning   = "running"
	ActionRunCompleted = "completed"
	ActionRunFailed    = "failed"
	ActionRunStopped   = "stopped"
)

// actionRunColumns は SELECT する列。
const actionRunColumns = `id, parent_session_id, ephemeral_session_id, turn_id, action, title, status,
	params_json, result_text, error_text, prompt_tokens, completion_tokens, cost_usd, cost_known, created_at, ended_at`

// ActionRun は action_runs テーブルの 1 行。
type ActionRun struct {
	ID                 string
	ParentSessionID    string
	EphemeralSessionID string
	TurnID             string
	Action             string
	Title              string
	Status             string
	ParamsJSON         string
	ResultText         string
	ErrorText          string
	PromptTokens       int
	CompletionTokens   int
	CostUSD            *float64
	CostKnown          bool
	CreatedAt          time.Time
	EndedAt            *time.Time
}

// ActionRunFinish はアクション実行の確定値。
type ActionRunFinish struct {
	Status           string
	ResultText       string
	ErrorText        string
	PromptTokens     int
	CompletionTokens int
	CostUSD          *float64
	CostKnown        bool
	EndedAt          time.Time
}

// ActionRuns は action_runs テーブルへの読み書きを担う。
type ActionRuns struct {
	db Execer
}

// Create は実行中のアクションを 1 行挿入する。
func (r *ActionRuns) Create(ctx context.Context, in ActionRun) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO action_runs (id, parent_session_id, ephemeral_session_id, turn_id, action, title, status,
		                          params_json, result_text, error_text, prompt_tokens, completion_tokens,
		                          cost_usd, cost_known, created_at, ended_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, nullableString(in.ParentSessionID), in.EphemeralSessionID, nullableString(in.TurnID), in.Action, in.Title, in.Status,
		nullableString(in.ParamsJSON), nullableString(in.ResultText), nullableString(in.ErrorText),
		in.PromptTokens, in.CompletionTokens, value(in.CostUSD), boolToInt(in.CostKnown),
		db.FormatTime(in.CreatedAt), formatTimePtr(in.EndedAt))
	if err != nil {
		return fmt.Errorf("アクション実行の作成に失敗しました: %w", err)
	}
	return nil
}

// SetTurnID は開始したターン ID を実行レコードへ関連付ける。
func (r *ActionRuns) SetTurnID(ctx context.Context, id, turnID string) error {
	res, err := r.db.ExecContext(ctx,
		"UPDATE action_runs SET turn_id = ? WHERE id = ? AND (turn_id IS NULL OR turn_id = '' OR turn_id = ?)",
		turnID, id, turnID)
	if err != nil {
		return fmt.Errorf("アクション実行のターンの更新に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// Finish は実行結果と利用量を確定する。
func (r *ActionRuns) Finish(ctx context.Context, id string, in ActionRunFinish) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE action_runs SET status = ?, result_text = ?, error_text = ?, prompt_tokens = ?,
		                        completion_tokens = ?, cost_usd = ?, cost_known = ?, ended_at = ?
		 WHERE id = ? AND status = ?`,
		in.Status, nullableString(in.ResultText), nullableString(in.ErrorText), in.PromptTokens,
		in.CompletionTokens, value(in.CostUSD), boolToInt(in.CostKnown), db.FormatTime(in.EndedAt), id, ActionRunRunning)
	if err != nil {
		return fmt.Errorf("アクション実行の更新に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	if affected > 0 {
		return nil
	}
	// 終了通知と起動時回収が競合しても、既に確定済みなら成功として扱う。
	var status string
	if err := r.db.QueryRowContext(ctx, "SELECT status FROM action_runs WHERE id = ?", id).Scan(&status); err != nil {
		return scanError(err)
	}
	if status != ActionRunRunning {
		return nil
	}
	return ErrNotFound
}

// Get はアクション実行を 1 件返す。
func (r *ActionRuns) Get(ctx context.Context, id string) (*ActionRun, error) {
	run, err := scanActionRun(r.db.QueryRowContext(ctx,
		"SELECT "+actionRunColumns+" FROM action_runs WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// GetBySessionID は一時セッションに紐づく実行を 1 件返す。
func (r *ActionRuns) GetBySessionID(ctx context.Context, sessionID string) (*ActionRun, error) {
	run, err := scanActionRun(r.db.QueryRowContext(ctx,
		"SELECT "+actionRunColumns+" FROM action_runs WHERE ephemeral_session_id = ?", sessionID))
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// ListRunning は起動時回収用に確定していないアクション実行を作成順に返す。
func (r *ActionRuns) ListRunning(ctx context.Context) ([]ActionRun, error) {
	return queryAll(ctx, r.db, "アクション実行",
		"SELECT "+actionRunColumns+" FROM action_runs WHERE status = ? ORDER BY created_at, id",
		[]any{ActionRunRunning}, 0, scanActionRun)
}

// GetForParent は親セッションに属する実行だけを返す。他親の ID は ErrNotFound。
func (r *ActionRuns) GetForParent(ctx context.Context, parentID, id string) (*ActionRun, error) {
	run, err := scanActionRun(r.db.QueryRowContext(ctx,
		"SELECT "+actionRunColumns+" FROM action_runs WHERE parent_session_id = ? AND id = ?", parentID, id))
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// nullableString は空文字を NULL として保存する。
func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// scanActionRun は 1 行を ActionRun へ変換する。
func scanActionRun(row scanner) (ActionRun, error) {
	var (
		run       ActionRun
		parentID  sql.NullString
		turnID    sql.NullString
		params    sql.NullString
		result    sql.NullString
		errorText sql.NullString
		cost      sql.NullFloat64
		costKnown int
		createdAt string
		endedAt   sql.NullString
	)
	if err := row.Scan(&run.ID, &parentID, &run.EphemeralSessionID, &turnID,
		&run.Action, &run.Title, &run.Status, &params, &result, &errorText,
		&run.PromptTokens, &run.CompletionTokens, &cost, &costKnown, &createdAt, &endedAt); err != nil {
		return ActionRun{}, scanError(err)
	}
	run.ParentSessionID = parentID.String
	run.TurnID = turnID.String
	run.ParamsJSON = params.String
	run.ResultText = result.String
	run.ErrorText = errorText.String
	run.CostUSD = floatPtr(cost)
	run.CostKnown = costKnown != 0
	var err error
	if run.CreatedAt, err = db.ParseTime(createdAt); err != nil {
		return ActionRun{}, err
	}
	if run.EndedAt, err = parseTimePtr(endedAt); err != nil {
		return ActionRun{}, err
	}
	return run, nil
}
