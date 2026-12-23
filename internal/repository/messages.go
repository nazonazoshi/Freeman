package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"freeman/internal/db"
)

// messageColumns は SELECT する列。
const messageColumns = `id, session_id, turn_id, seq, role, content, parts_json,
	tool_calls_json, tool_call_id, duration_ms, started_at, ended_at, created_at`

// Message は messages テーブルの 1 行。transcript の投影。
type Message struct {
	ID            int64
	SessionID     string
	TurnID        *string
	Seq           int
	Role          string
	Content       string
	PartsJSON     *string
	ToolCallsJSON *string
	ToolCallID    *string
	// DurationMS はツール実行の所要時間（ミリ秒）。role=tool のみ入る。
	DurationMS *int64
	// StartedAt はツール実行の開始時刻。role=tool のみ入る。
	StartedAt *time.Time
	// EndedAt はツール実行の終了時刻。role=tool のみ入る。
	EndedAt   *time.Time
	CreatedAt time.Time
}

// Messages は messages テーブルへの読み書きを担う。
type Messages struct {
	db Execer
}

// Create はメッセージを 1 行挿入し、採番された ID を返す。
func (r *Messages) Create(ctx context.Context, in Message) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO messages (session_id, turn_id, seq, role, content, parts_json,
		                       tool_calls_json, tool_call_id, duration_ms, started_at, ended_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.SessionID, value(in.TurnID), in.Seq, in.Role, in.Content,
		value(in.PartsJSON), value(in.ToolCallsJSON), value(in.ToolCallID), value(in.DurationMS),
		formatTimePtr(in.StartedAt), formatTimePtr(in.EndedAt),
		db.FormatTime(in.CreatedAt))
	if err != nil {
		return 0, fmt.Errorf("メッセージの作成に失敗しました: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("メッセージ ID の取得に失敗しました: %w", err)
	}
	return id, nil
}

// Upsert は seq の位置のメッセージを書き込み、行 ID を返す。同じ位置に行があれば置き換える。
//
// 実行中の assistant 本文の部分保存と、その確定上書きが同じ位置を共有するため、
// 追記の投影は Create ではなくこのメソッドを使う（R-SES-4）。
func (r *Messages) Upsert(ctx context.Context, in Message) (int64, error) {
	var id int64
	err := r.db.QueryRowContext(ctx,
		`INSERT INTO messages (session_id, turn_id, seq, role, content, parts_json,
		                       tool_calls_json, tool_call_id, duration_ms, started_at, ended_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id, seq) DO UPDATE SET
		   turn_id = excluded.turn_id,
		   role = excluded.role,
		   content = excluded.content,
		   parts_json = excluded.parts_json,
		   tool_calls_json = excluded.tool_calls_json,
		   tool_call_id = excluded.tool_call_id,
		   duration_ms = excluded.duration_ms,
		   started_at = excluded.started_at,
		   ended_at = excluded.ended_at
		 RETURNING id`,
		in.SessionID, value(in.TurnID), in.Seq, in.Role, in.Content,
		value(in.PartsJSON), value(in.ToolCallsJSON), value(in.ToolCallID), value(in.DurationMS),
		formatTimePtr(in.StartedAt), formatTimePtr(in.EndedAt),
		db.FormatTime(in.CreatedAt)).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("メッセージの書き込みに失敗しました: %w", err)
	}
	return id, nil
}

// ListBySession はセッションのメッセージを transcript 順に返す。
func (r *Messages) ListBySession(ctx context.Context, sessionID string) ([]Message, error) {
	return queryAll(ctx, r.db, "メッセージ",
		"SELECT "+messageColumns+" FROM messages WHERE session_id = ? ORDER BY seq",
		[]any{sessionID}, 0, scanMessage)
}

// ListRunningPartials は実行中ターンの行のうち、fromSeq 以降に在るものを seq の昇順で返す。
//
// 部分保存は transcript に対応する行を持たず、DB のこの行だけで存在する（R-SES-4）。
// transcript の投影を作り直すと行ごと消えてしまうため、削除前に退避するために使う。
// fromSeq には投影後の transcript の項目数を渡す（保持した行と投影の行が衝突しない）。
func (r *Messages) ListRunningPartials(ctx context.Context, sessionID string, fromSeq int) ([]Message, error) {
	return queryAll(ctx, r.db, "部分保存",
		"SELECT "+messageColumns+" FROM messages"+
			" WHERE session_id = ? AND seq >= ?"+
			" AND turn_id IN (SELECT id FROM turns WHERE status = ?)"+
			" ORDER BY seq",
		[]any{sessionID, fromSeq, TurnRunning}, 0, scanMessage)
}

// DeleteBySession はセッションのメッセージを全削除する。
// attachments.message_id は ON DELETE SET NULL で NULL になる。
func (r *Messages) DeleteBySession(ctx context.Context, sessionID string) error {
	if _, err := r.db.ExecContext(ctx, "DELETE FROM messages WHERE session_id = ?", sessionID); err != nil {
		return fmt.Errorf("メッセージの全削除に失敗しました: %w", err)
	}
	return nil
}

// DeleteFromSeq は指定位置以降のメッセージを削除する。
// ターン確定時に破棄した応答の部分保存行など、transcript の末尾以降に残る行を片付ける。
func (r *Messages) DeleteFromSeq(ctx context.Context, sessionID string, fromSeq int) error {
	if _, err := r.db.ExecContext(ctx,
		"DELETE FROM messages WHERE session_id = ? AND seq >= ?", sessionID, fromSeq); err != nil {
		return fmt.Errorf("末尾メッセージの削除に失敗しました: %w", err)
	}
	return nil
}

// scanMessage は 1 行を Message へ変換する。
func scanMessage(row scanner) (Message, error) {
	var (
		message   Message
		turnID    sql.NullString
		parts     sql.NullString
		toolCalls sql.NullString
		toolID    sql.NullString
		duration  sql.NullInt64
		startedAt sql.NullString
		endedAt   sql.NullString
		createdAt string
	)
	if err := row.Scan(&message.ID, &message.SessionID, &turnID, &message.Seq, &message.Role,
		&message.Content, &parts, &toolCalls, &toolID, &duration, &startedAt, &endedAt, &createdAt); err != nil {
		return Message{}, scanError(err)
	}
	message.TurnID = stringPtr(turnID)
	message.PartsJSON = stringPtr(parts)
	message.ToolCallsJSON = stringPtr(toolCalls)
	message.ToolCallID = stringPtr(toolID)
	message.DurationMS = int64Ptr(duration)
	var err error
	if message.StartedAt, err = parseTimePtr(startedAt); err != nil {
		return Message{}, err
	}
	if message.EndedAt, err = parseTimePtr(endedAt); err != nil {
		return Message{}, err
	}
	parsed, err := db.ParseTime(createdAt)
	if err != nil {
		return Message{}, err
	}
	message.CreatedAt = parsed
	return message, nil
}
