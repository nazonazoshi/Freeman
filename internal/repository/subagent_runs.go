package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"freeman/internal/db"
)

// runColumns は SELECT する列。Create の INSERT 列と同じ順にする。
const runColumns = `id, parent_session_id, parent_turn_id, child_session_id, child_turn_id,
	preset, label, task, provider, model, status, error, calls,
	prompt_tokens, completion_tokens, cached_tokens, cost_usd,
	started_at, ended_at, notified_at, async`

// RunStatus は subagent_runs.status の値（仕様書 §6）。
//
// 状態変換（実行結果 → status）は上位層（subagent パッケージ）が行い、
// このパッケージは値をそのまま保存・復元するだけにする。
type RunStatus string

const (
	// RunRunning は実行中の run。
	RunRunning RunStatus = "running"
	// RunCompleted は正常完了した run。
	RunCompleted RunStatus = "completed"
	// RunFailed は失敗した run。
	RunFailed RunStatus = "failed"
	// RunInterrupted は中断された run。
	RunInterrupted RunStatus = "interrupted"
	// RunStopped は停止された run。
	RunStopped RunStatus = "stopped"
)

// Valid は既知のステータスかを返す。
func (s RunStatus) Valid() bool {
	switch s {
	case RunRunning, RunCompleted, RunFailed, RunInterrupted, RunStopped:
		return true
	default:
		return false
	}
}

// Run は subagent_runs テーブルの 1 行。1 run = 1 行で、本文は保存しない。
type Run struct {
	ID               string
	ParentSessionID  string
	ParentTurnID     *string
	ChildSessionID   string
	ChildTurnID      *string
	Preset           *string
	Label            *string
	Task             string
	Provider         string
	Model            string
	Status           RunStatus
	Error            *string
	Calls            int
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CostUSD          *float64
	StartedAt        time.Time
	EndedAt          *time.Time
	// NotifiedAt は完了通知の対象になった時刻。第1期は EndedAt と同じ値を入れる（R-SUB-17a）。
	NotifiedAt *time.Time
	// Async は第2期の非同期実行で作られた run かを表す（migration 0006）。
	Async bool
}

// RunFinish は run 確定時に書き込む値。
type RunFinish struct {
	// ChildTurnID は子セッションのターン ID。
	ChildTurnID      *string
	Status           RunStatus
	Error            *string
	Calls            int
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CostUSD          *float64
	EndedAt          time.Time
	NotifiedAt       *time.Time
}

// SubagentRuns は subagent_runs テーブルへの読み書きを担う。
type SubagentRuns struct {
	db Execer
}

// Create は run を 1 行挿入する。
func (r *SubagentRuns) Create(ctx context.Context, in Run) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO subagent_runs (id, parent_session_id, parent_turn_id, child_session_id, child_turn_id,
		                            preset, label, task, provider, model, status, error, calls,
		                            prompt_tokens, completion_tokens, cached_tokens, cost_usd,
		                            started_at, ended_at, notified_at, async)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.ParentSessionID, value(in.ParentTurnID), in.ChildSessionID, value(in.ChildTurnID),
		value(in.Preset), value(in.Label), in.Task, in.Provider, in.Model, string(in.Status),
		value(in.Error), in.Calls, in.PromptTokens, in.CompletionTokens, in.CachedTokens,
		value(in.CostUSD), db.FormatTime(in.StartedAt), formatTimePtr(in.EndedAt),
		formatTimePtr(in.NotifiedAt), boolToInt(in.Async))
	if err != nil {
		return fmt.Errorf("サブエージェント実行の作成に失敗しました: %w", err)
	}
	return nil
}

// Finish は run の結果を 1 回で書き込む。
// Finish は running の run を終端確定する。
//
// 既に終端確定済みの行は更新しない（中断の後片付けと実行側の確定が競合しても
// 先に確定した方を上書きしない）。対象が無ければ ErrNotFound を返す。
func (r *SubagentRuns) Finish(ctx context.Context, id string, in RunFinish) error {
	return execUpdate(ctx, r.db, "サブエージェント実行",
		`UPDATE subagent_runs SET child_turn_id = ?, status = ?, error = ?, calls = ?,
		                         prompt_tokens = ?, completion_tokens = ?, cached_tokens = ?,
		                         cost_usd = ?, ended_at = ?, notified_at = ?
		 WHERE id = ? AND status = ?`,
		value(in.ChildTurnID), string(in.Status), value(in.Error), in.Calls,
		in.PromptTokens, in.CompletionTokens, in.CachedTokens, value(in.CostUSD),
		db.FormatTime(in.EndedAt), formatTimePtr(in.NotifiedAt), id, string(RunRunning))
}

// InterruptRunning は running のまま残った run を interrupted で確定する（§4.3.5）。
//
// 起動時回復で子ターンを error にした後に呼ぶ。reason は error 列へ書き、at は
// ended_at と notified_at の両方へ入れる。更新した件数を返す。
func (r *SubagentRuns) InterruptRunning(ctx context.Context, reason string, at time.Time) (int, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE subagent_runs SET status = ?, error = ?, ended_at = ?, notified_at = ?
		 WHERE status = ?`,
		string(RunInterrupted), reason, db.FormatTime(at), db.FormatTime(at), string(RunRunning))
	if err != nil {
		return 0, fmt.Errorf("サブエージェント実行の中断確定に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	return int(affected), nil
}

// Get は run を 1 件返す。存在しなければ ErrNotFound。
func (r *SubagentRuns) Get(ctx context.Context, id string) (*Run, error) {
	run, err := scanRun(r.db.QueryRowContext(ctx,
		"SELECT "+runColumns+" FROM subagent_runs WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// ListByParent は親セッションの run を新しい順に返す。
func (r *SubagentRuns) ListByParent(ctx context.Context, parentSessionID string) ([]Run, error) {
	return queryAll(ctx, r.db, "サブエージェント実行",
		"SELECT "+runColumns+" FROM subagent_runs WHERE parent_session_id = ?"+
			" ORDER BY started_at DESC, id DESC",
		[]any{parentSessionID}, 0, scanRun)
}

// ListRunning は running の run をすべて返す。
//
// アプリ終了時に、親ターンが終了して裏で動く非同期の子も含めて止めるために使う。
func (r *SubagentRuns) ListRunning(ctx context.Context) ([]Run, error) {
	return queryAll(ctx, r.db, "サブエージェント実行",
		"SELECT "+runColumns+" FROM subagent_runs WHERE status = ?"+
			" ORDER BY started_at DESC, id DESC",
		[]any{string(RunRunning)}, 0, scanRun)
}

// ListRunningByParentTurn は親ターンが起動した running の run を返す。
//
// 親ターンの停止時に、そこから起動された非同期の子も止めるために使う。
// 同期の子も親ターン配下になるが、停止は冪等なので呼び出し側は区別しない。
func (r *SubagentRuns) ListRunningByParentTurn(ctx context.Context, parentTurnID string) ([]Run, error) {
	return queryAll(ctx, r.db, "サブエージェント実行",
		"SELECT "+runColumns+" FROM subagent_runs WHERE parent_turn_id = ? AND status = ?"+
			" ORDER BY started_at DESC, id DESC",
		[]any{parentTurnID, string(RunRunning)}, 0, scanRun)
}

// LabelsByChildSessions は子セッション ID ごとのラベルを返す（M4 の一覧用）。
//
// 同じ子セッションに複数の run がある場合は最新 run（started_at 降順・id 降順）の
// ラベルを返す。最新 run のラベルが NULL のときは古い run のラベルを返さない
// （その子セッションは map に現れない）。ラベルの無い run しか無い子セッションも
// map に現れない。
func (r *SubagentRuns) LabelsByChildSessions(
	ctx context.Context, childSessionIDs []string,
) (map[string]string, error) {
	labels := make(map[string]string, len(childSessionIDs))
	if len(childSessionIDs) == 0 {
		return labels, nil
	}
	// IN 句のプレースホルダは要素数だけ並べる（ID は値として渡し、SQL へ埋め込まない）。
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(childSessionIDs)), ",")
	args := make([]any, 0, len(childSessionIDs))
	for _, id := range childSessionIDs {
		args = append(args, id)
	}
	// 子ごとに最新 run を 1 行に絞ってから label を読む。label で先に絞ると、
	// 最新 run の label が NULL のときに古い run の label を拾ってしまう。
	rows, err := r.db.QueryContext(ctx,
		`SELECT child_session_id, label FROM (
		     SELECT child_session_id, label,
		            ROW_NUMBER() OVER (
		                PARTITION BY child_session_id ORDER BY started_at DESC, id DESC
		            ) AS run_rank
		     FROM subagent_runs WHERE child_session_id IN (`+placeholders+`)
		 ) WHERE run_rank = 1 AND label IS NOT NULL`, args...)
	if err != nil {
		return nil, fmt.Errorf("サブエージェント実行の取得に失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var childID, label string
		if err := rows.Scan(&childID, &label); err != nil {
			return nil, fmt.Errorf("サブエージェント実行の読み取りに失敗しました: %w", err)
		}
		labels[childID] = label
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("サブエージェント実行の取得に失敗しました: %w", err)
	}
	return labels, nil
}

// scanRun は 1 行を Run へ変換する。
func scanRun(row scanner) (Run, error) {
	var (
		run          Run
		parentTurnID sql.NullString
		childTurnID  sql.NullString
		preset       sql.NullString
		label        sql.NullString
		status       string
		errorMessage sql.NullString
		cost         sql.NullFloat64
		startedAt    string
		endedAt      sql.NullString
		notifiedAt   sql.NullString
		async        int
	)
	if err := row.Scan(&run.ID, &run.ParentSessionID, &parentTurnID, &run.ChildSessionID, &childTurnID,
		&preset, &label, &run.Task, &run.Provider, &run.Model, &status, &errorMessage, &run.Calls,
		&run.PromptTokens, &run.CompletionTokens, &run.CachedTokens, &cost,
		&startedAt, &endedAt, &notifiedAt, &async); err != nil {
		return Run{}, scanError(err)
	}
	run.ParentTurnID = stringPtr(parentTurnID)
	run.ChildTurnID = stringPtr(childTurnID)
	run.Preset = stringPtr(preset)
	run.Label = stringPtr(label)
	run.Status = RunStatus(status)
	if !run.Status.Valid() {
		return Run{}, fmt.Errorf("サブエージェント実行のステータスが不正です: %q", status)
	}
	run.Error = stringPtr(errorMessage)
	run.CostUSD = floatPtr(cost)
	var err error
	if run.StartedAt, err = db.ParseTime(startedAt); err != nil {
		return Run{}, err
	}
	if run.EndedAt, err = parseTimePtr(endedAt); err != nil {
		return Run{}, err
	}
	if run.NotifiedAt, err = parseTimePtr(notifiedAt); err != nil {
		return Run{}, err
	}
	run.Async = async != 0
	return run, nil
}

// ListUnnotified は通知待ちの async run を古い順に返す。
//
// 条件は async=1 かつ notified_at IS NULL かつ ended_at IS NOT NULL（第2期計画書 §6.1）。
func (r *SubagentRuns) ListUnnotified(ctx context.Context, parentSessionID string) ([]Run, error) {
	return queryAll(ctx, r.db, "サブエージェント実行",
		"SELECT "+runColumns+" FROM subagent_runs"+
			" WHERE parent_session_id = ? AND async = 1 AND notified_at IS NULL AND ended_at IS NOT NULL"+
			" ORDER BY ended_at ASC, id ASC",
		[]any{parentSessionID}, 0, scanRun)
}

// MarkNotified は指定 run の notified_at を書き込む。ids が空なら SQL を発行せず 0 を返す。
//
// 既に notified_at が入っている行は更新しない（冪等）。
func (r *SubagentRuns) MarkNotified(ctx context.Context, ids []string, at time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	args = append(args, db.FormatTime(at))
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE subagent_runs SET notified_at = ? WHERE id IN ("+placeholders+") AND notified_at IS NULL",
		args...)
	if err != nil {
		return 0, fmt.Errorf("サブエージェント実行の通知確定に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	return int(affected), nil
}

// ListRecentByParent は親の run を新しい順に最大 limit 件返す（status 一覧・UI パネル用）。
// limit<=0 では空を返す（無制限の意味では使わない）。
func (r *SubagentRuns) ListRecentByParent(ctx context.Context, parentSessionID string, limit int) ([]Run, error) {
	if limit < 0 {
		limit = 0
	}
	return queryAll(ctx, r.db, "サブエージェント実行",
		"SELECT "+runColumns+" FROM subagent_runs WHERE parent_session_id = ?"+
			" ORDER BY started_at DESC, id DESC LIMIT ?",
		[]any{parentSessionID, limit}, 0, scanRun)
}
