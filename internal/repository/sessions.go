package repository

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"freeman/internal/db"
)

// sessionColumns は SELECT する列。
//
// 列を足すときは Create（INSERT）と scanSession（Scan）を同じ順で直す。
// 片方だけ直してもコンパイルは通り、全セッション読み込みが壊れる。
const sessionColumns = `id, cwd, title, provider, model, kind, parent_id, parent_turn_id, preset,
	transcript_sha256, ephemeral, created_at, updated_at, deleted_at`

// セッションの種別（sessions.kind）。
const (
	// KindRoot は通常のセッション。
	KindRoot = "root"
	// KindSubagent はサブエージェントの子セッション。
	KindSubagent = "subagent"
)

// Session は sessions テーブルの 1 行。
type Session struct {
	ID       string
	CWD      string
	Title    *string
	Provider string
	Model    string
	// Kind は root / subagent。
	Kind string
	// ParentID は親セッション ID。通常のセッションは nil。
	ParentID *string
	// ParentTurnID は subagent ツールを呼んだ親ターン ID。
	ParentTurnID *string
	// Preset は使ったプリセット名。指定が無ければ nil。
	Preset           *string
	TranscriptSHA256 *string
	// Ephemeral はアクション実行用の一時セッションかを表す。
	Ephemeral bool
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
}

// ListOptions は一覧の絞り込み。
type ListOptions struct {
	// IncludeTrashed は deleted_at が立ったセッションも含める。
	IncludeTrashed bool
	// Limit は返す最大件数。0 以下なら上限なし（既存の呼び出し向け）。
	Limit int
	// Cursor は前ページ末尾の (updated_at, id)。その後ろの行だけを返す。
	Cursor *SessionCursor
	// Kind は種別で絞る。空なら種別を絞らない。
	Kind string
	// CWD は指定した作業ディレクトリのセッションだけに絞る。nil なら絞らない。
	CWD *string
	// ExcludeEphemeral はアクション実行用の一時セッションを除外する。
	ExcludeEphemeral bool
	// EphemeralOnly は回収対象の一時セッションだけに絞る。
	EphemeralOnly bool
}

// SessionCursor は一覧の続きを読むための (updated_at, id) の組。
type SessionCursor struct {
	UpdatedAt time.Time
	ID        string
}

// EncodeSessionCursor はカーソルを不透明文字列（base64url）へ符号化する。
// 中身は "updated_at|id" で、updated_at は DB 保存形式（ミリ秒 UTC）。
func EncodeSessionCursor(c SessionCursor) string {
	raw := db.FormatTime(c.UpdatedAt) + "|" + c.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeSessionCursor は符号化済みカーソルを復号する。不正ならエラーを返す。
func DecodeSessionCursor(encoded string) (SessionCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return SessionCursor{}, fmt.Errorf("カーソルの形式が不正です: %w", err)
	}
	updatedAt, id, ok := strings.Cut(string(raw), "|")
	if !ok || id == "" {
		return SessionCursor{}, fmt.Errorf("カーソルの形式が不正です")
	}
	parsed, err := db.ParseTime(updatedAt)
	if err != nil {
		return SessionCursor{}, fmt.Errorf("カーソルの形式が不正です: %w", err)
	}
	return SessionCursor{UpdatedAt: parsed, ID: id}, nil
}

// Sessions は sessions テーブルへの読み書きを担う。
type Sessions struct {
	db Execer
}

// Create はセッションを 1 行挿入する。
//
// Kind が空のときは root を入れる。既存の呼び出し元は種別を指定しない。
func (r *Sessions) Create(ctx context.Context, in Session) error {
	kind := in.Kind
	if kind == "" {
		kind = KindRoot
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO sessions (id, cwd, title, provider, model, kind, parent_id, parent_turn_id, preset,
		                       transcript_sha256, ephemeral, created_at, updated_at, deleted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.CWD, value(in.Title), in.Provider, in.Model, kind,
		value(in.ParentID), value(in.ParentTurnID), value(in.Preset),
		value(in.TranscriptSHA256), boolToInt(in.Ephemeral),
		db.FormatTime(in.CreatedAt), db.FormatTime(in.UpdatedAt), formatTimePtr(in.DeletedAt))
	if err != nil {
		return fmt.Errorf("セッションの作成に失敗しました: %w", err)
	}
	return nil
}

// Get はセッションを 1 件返す。存在しなければ ErrNotFound。
func (r *Sessions) Get(ctx context.Context, id string) (*Session, error) {
	session, err := scanSession(r.db.QueryRowContext(ctx,
		"SELECT "+sessionColumns+" FROM sessions WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	return &session, nil
}

// ListByIDs は指定した ID の削除されていないセッションを返す。
// 存在しない ID は結果に含めず、返却順は保証しない。
func (r *Sessions) ListByIDs(ctx context.Context, ids []string) ([]Session, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	return queryAll(ctx, r.db, "セッション",
		"SELECT "+sessionColumns+" FROM sessions"+
			" WHERE deleted_at IS NULL AND id IN ("+placeholders+")",
		args, len(ids), scanSession)
}

// List はセッションを更新日時の新しい順に返す。
// Limit が正ならその件数だけ返し、Cursor があればその (updated_at, id) より後ろを返す。
func (r *Sessions) List(ctx context.Context, opts ListOptions) ([]Session, error) {
	query := "SELECT " + sessionColumns + " FROM sessions"
	conds := []string{}
	args := []any{}
	if !opts.IncludeTrashed {
		conds = append(conds, "deleted_at IS NULL")
	}
	if opts.Kind != "" {
		conds = append(conds, "kind = ?")
		args = append(args, opts.Kind)
	}
	if opts.CWD != nil {
		conds = append(conds, "cwd = ?")
		args = append(args, *opts.CWD)
	}
	if opts.ExcludeEphemeral {
		conds = append(conds, "ephemeral = 0")
	}
	if opts.EphemeralOnly {
		conds = append(conds, "ephemeral = 1")
	}
	if opts.Cursor != nil {
		conds = append(conds, "(updated_at < ? OR (updated_at = ? AND id < ?))")
		raw := db.FormatTime(opts.Cursor.UpdatedAt)
		args = append(args, raw, raw, opts.Cursor.ID)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY updated_at DESC, id DESC"
	if opts.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, opts.Limit)
	}
	return queryAll(ctx, r.db, "セッション", query, args, 0, scanSession)
}

// ListRecentPerCWD は削除されていない通常セッション（root・非一時）を
// cwd ごとに更新日時の新しい順で最大 limitPerCWD 件ずつ返す。
// excludeID が空でなければそのセッションを除く（現在のセッションを出さない）。
// 並びは全 cwd を混ぜた更新日時の新しい順（同着は id の降順）。
// limitPerCWD が 0 以下なら空を返す。
func (r *Sessions) ListRecentPerCWD(ctx context.Context, limitPerCWD int, excludeID string) ([]Session, error) {
	if limitPerCWD <= 0 {
		return nil, nil
	}
	excludeCond := ""
	args := []any{KindRoot}
	if excludeID != "" {
		excludeCond = " AND id <> ?"
		args = append(args, excludeID)
	}
	args = append(args, limitPerCWD)
	query := "SELECT " + sessionColumns + " FROM (" +
		"SELECT " + sessionColumns + "," +
		" ROW_NUMBER() OVER (PARTITION BY cwd ORDER BY updated_at DESC, id DESC) AS rn" +
		" FROM sessions WHERE deleted_at IS NULL AND kind = ? AND ephemeral = 0" + excludeCond +
		") WHERE rn <= ? ORDER BY updated_at DESC, id DESC"
	return queryAll(ctx, r.db, "セッション", query, args, 0, scanSession)
}

// Children は親セッションの子セッションを古い順に返す（R-SUB-17）。
//
// 親 ID を複数渡すと 1 クエリでまとめて引く（一覧の N+1 を避けるため、R-SUB-20）。
// 削除済みの子は含めない。
func (r *Sessions) Children(ctx context.Context, parentIDs ...string) ([]Session, error) {
	if len(parentIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(parentIDs)), ",")
	args := make([]any, 0, len(parentIDs))
	for _, parentID := range parentIDs {
		args = append(args, parentID)
	}
	return queryAll(ctx, r.db, "子セッション",
		"SELECT "+sessionColumns+" FROM sessions"+
			" WHERE deleted_at IS NULL AND parent_id IN ("+placeholders+")"+
			" ORDER BY created_at, id",
		args, 0, scanSession)
}

// Rename はタイトルと更新日時を更新する。
func (r *Sessions) Rename(ctx context.Context, id, title string, now time.Time) error {
	return execUpdate(ctx, r.db, "セッションのタイトル",
		"UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?",
		title, db.FormatTime(now), id)
}

// SetTitleIfEmpty はタイトル未設定のときだけタイトルを付ける。
// 既にタイトルがあれば false を返す。
func (r *Sessions) SetTitleIfEmpty(ctx context.Context, id, title string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		"UPDATE sessions SET title = ?, updated_at = ? WHERE id = ? AND (title IS NULL OR title = '')",
		title, db.FormatTime(now), id)
	if err != nil {
		return false, fmt.Errorf("セッションのタイトル設定に失敗しました: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	return affected > 0, nil
}

// GetConfigSnapshot はセッション設定スナップショットの JSON を返す。
// スナップショットが無い行では空文字を返す。
func (r *Sessions) GetConfigSnapshot(ctx context.Context, id string) (string, error) {
	var snapshot sql.NullString
	err := r.db.QueryRowContext(ctx,
		"SELECT config_snapshot FROM sessions WHERE id = ?", id).Scan(&snapshot)
	if err != nil {
		return "", scanError(err)
	}
	if !snapshot.Valid {
		return "", nil
	}
	return snapshot.String, nil
}

// SetConfigSnapshot はセッション設定スナップショットの JSON を保存する。
// updated_at は上げない（設定の部分更新で一覧の並び順を変えないため）。
func (r *Sessions) SetConfigSnapshot(ctx context.Context, id, snapshotJSON string) error {
	return execUpdate(ctx, r.db, "セッション設定スナップショット",
		"UPDATE sessions SET config_snapshot = ? WHERE id = ?", snapshotJSON, id)
}

// SetModel はセッションのモデルと更新日時を更新する。
func (r *Sessions) SetModel(ctx context.Context, id, model string, now time.Time) error {
	return execUpdate(ctx, r.db, "セッションのモデル",
		"UPDATE sessions SET model = ?, updated_at = ? WHERE id = ?",
		model, db.FormatTime(now), id)
}

// SetProviderModel はセッションのプロバイダ・モデルと更新日時を更新する。
func (r *Sessions) SetProviderModel(ctx context.Context, id, provider, model string, now time.Time) error {
	return execUpdate(ctx, r.db, "セッションのプロバイダとモデル",
		"UPDATE sessions SET provider = ?, model = ?, updated_at = ? WHERE id = ?",
		provider, model, db.FormatTime(now), id)
}

// SetTranscriptHash は同期済み transcript のハッシュと更新日時を保存する。
func (r *Sessions) SetTranscriptHash(ctx context.Context, id, hash string, now time.Time) error {
	return execUpdate(ctx, r.db, "transcript ハッシュ",
		"UPDATE sessions SET transcript_sha256 = ?, updated_at = ? WHERE id = ?",
		hash, db.FormatTime(now), id)
}

// Touch は更新日時だけを進める。
func (r *Sessions) Touch(ctx context.Context, id string, now time.Time) error {
	return execUpdate(ctx, r.db, "セッション",
		"UPDATE sessions SET updated_at = ? WHERE id = ?", db.FormatTime(now), id)
}

// Trash は deleted_at を立てて削除済みにする。
func (r *Sessions) Trash(ctx context.Context, id string, now time.Time) error {
	return execUpdate(ctx, r.db, "セッションの削除",
		"UPDATE sessions SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL",
		db.FormatTime(now), id)
}

// TrashTree は複数セッションの deleted_at を 1 文で立てる（R-SUB-17 の子孫削除）。
//
// 1 文なので部分的な更新は起きない。対象がすべて削除済みでもエラーにしない
// （呼び出し側が対象を収集してから渡す）。
func (r *Sessions) TrashTree(ctx context.Context, ids []string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	args = append(args, db.FormatTime(now))
	for _, id := range ids {
		args = append(args, id)
	}
	if _, err := r.db.ExecContext(ctx,
		"UPDATE sessions SET deleted_at = ? WHERE deleted_at IS NULL AND id IN ("+placeholders+")",
		args...); err != nil {
		return fmt.Errorf("セッションの削除に失敗しました: %w", err)
	}
	return nil
}

// RestoreTree は複数セッションの deleted_at を 1 文で消し（ゴミ箱からの復元）、
// ルート行だけ updated_at を now へ進める（TrashTree のミラー）。
//
// 1 文なので部分的な更新は起きない。子孫の updated_at は変えない
// （親が最新になることで、直後の保持掃除で再びゴミ箱行きにならないため）。
// 対象が空なら何もしない。
//
// 更新行数を検証し、対象行が 1 件も更新できなければ ErrNotFound を返す
// （ルートが既に物理削除されていたり、削除済みでなかったりした場合）。
// 呼出し側はこのエラーで移動済みディレクトリを戻すロールバックを行う。
func (r *Sessions) RestoreTree(ctx context.Context, ids []string, rootID string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	rootIncluded := slices.Contains(ids, rootID)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	// 1 つ目の ? は CASE の id、2 つ目は CASE の now、残りは IN の ID 列。
	args := make([]any, 0, len(ids)+2)
	args = append(args, rootID, db.FormatTime(now))
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE sessions SET deleted_at = NULL, updated_at = CASE WHEN id = ? THEN ? ELSE updated_at END WHERE deleted_at IS NOT NULL AND id IN ("+placeholders+")",
		args...)
	if err != nil {
		return fmt.Errorf("セッションの復元に失敗しました: %w", err)
	}
	if !rootIncluded {
		return nil
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新行数の取得に失敗しました: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, rootID)
	}
	return nil
}

// PurgeTarget は物理削除するセッション 1 件。
type PurgeTarget struct {
	// ID はセッション ID。
	ID string
	// StorageKey は削除するディレクトリ名（ID と同じ）。
	StorageKey string
}

// ListPurgeable は削除済みセッションのうち、基準日時より前に削除されたものを古い順に返す。
//
// 子セッションは親の DELETE で CASCADE するため、親（kind = root）だけを返す。
// 親を持たない削除済みの子が残っていても、id をそのまま返して回収できるようにする。
func (r *Sessions) ListPurgeable(ctx context.Context, before time.Time, limit int) ([]PurgeTarget, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT s.id FROM sessions s
		 WHERE s.deleted_at IS NOT NULL AND s.deleted_at < ?
		   AND NOT EXISTS (SELECT 1 FROM sessions p WHERE p.id = s.parent_id)
		 ORDER BY s.deleted_at, s.id
		 LIMIT ?`, db.FormatTime(before), limit)
	if err != nil {
		return nil, fmt.Errorf("物理削除の対象の取得に失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var targets []PurgeTarget
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, scanError(err)
		}
		targets = append(targets, PurgeTarget{ID: id, StorageKey: id})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("物理削除の対象の取得に失敗しました: %w", err)
	}
	return targets, nil
}

// CountPurgeable は ListPurgeable が返す件数を数える。
func (r *Sessions) CountPurgeable(ctx context.Context, before time.Time) (int, error) {
	var count int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sessions s
		 WHERE s.deleted_at IS NOT NULL AND s.deleted_at < ?
		   AND NOT EXISTS (SELECT 1 FROM sessions p WHERE p.id = s.parent_id)`,
		db.FormatTime(before)).Scan(&count); err != nil {
		return 0, fmt.Errorf("物理削除の対象の件数の取得に失敗しました: %w", err)
	}
	return count, nil
}

// ListTrashedRoots はゴミ箱の中のルートセッションを削除日時の新しい順に返す。
//
// 復元対象の単位はルートだけであり、子セッションと一時セッション（ephemeral）は含めない。
// limit が 0 以下なら上限なしで返し、offset が負なら 0 として扱う。
// 同じ deleted_at の行は id 降順に並べる。
func (r *Sessions) ListTrashedRoots(ctx context.Context, limit, offset int) ([]Session, error) {
	if offset < 0 {
		offset = 0
	}
	query := "SELECT " + sessionColumns + " FROM sessions" +
		" WHERE parent_id IS NULL AND deleted_at IS NOT NULL AND ephemeral = 0" +
		" ORDER BY deleted_at DESC, id DESC"
	args := []any{}
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	} else if offset > 0 {
		// 上限なしで続きから取る場合は LIMIT -1（無制限）でオフセットを効かせる。
		query += " LIMIT -1 OFFSET ?"
		args = append(args, offset)
	}
	capacity := max(limit, 0)
	return queryAll(ctx, r.db, "ゴミ箱のセッション", query, args, capacity, scanSession)
}

// CountTrashedRoots は ListTrashedRoots が返す件数を数える。
func (r *Sessions) CountTrashedRoots(ctx context.Context) (int, error) {
	var count int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sessions
		 WHERE parent_id IS NULL AND deleted_at IS NOT NULL AND ephemeral = 0`).Scan(&count); err != nil {
		return 0, fmt.Errorf("ゴミ箱のセッションの件数の取得に失敗しました: %w", err)
	}
	return count, nil
}

// CountLiveRootsByCWD は指定した cwd で保持中の通常セッションの件数を数える。
//
// 子セッション・一時セッション・削除済みセッションは数えない。
func (r *Sessions) CountLiveRootsByCWD(ctx context.Context, cwd string) (int, error) {
	var count int
	if err := r.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sessions WHERE kind = ? AND ephemeral = 0 AND deleted_at IS NULL AND cwd = ?",
		KindRoot, cwd).Scan(&count); err != nil {
		return 0, fmt.Errorf("セッションの件数の取得に失敗しました: %w", err)
	}
	return count, nil
}

// ListLiveCWDs は保持中ルート（子・一時・削除済みを除く）の distinct な cwd 一覧を返す。
// 並びは cwd 昇順で決定性を持たせ、起動時・全体掃除の走査対象に使う。
func (r *Sessions) ListLiveCWDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT cwd FROM sessions
		 WHERE kind = ? AND ephemeral = 0 AND deleted_at IS NULL
		 ORDER BY cwd ASC`, KindRoot)
	if err != nil {
		return nil, fmt.Errorf("保持中セッションの cwd 一覧の取得に失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()
	cwds := []string{}
	for rows.Next() {
		var cwd string
		if err := rows.Scan(&cwd); err != nil {
			return nil, scanError(err)
		}
		cwds = append(cwds, cwd)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("保持中セッションの cwd 一覧の取得に失敗しました: %w", err)
	}
	return cwds, nil
}

// ListLiveRootsByCWDOldest は指定した cwd で保持中の通常セッションを更新日時の古い順に返す。
//
// 自動ゴミ箱行きと復元時の押し出しで、まず送る候補を引くための取得である。
// 同じ updated_at の行は id 昇順に並べる。limit が正ならその件数だけ返し、
// 0 以下なら全件を返す。子セッション・一時セッション・削除済みセッションは含めない。
func (r *Sessions) ListLiveRootsByCWDOldest(ctx context.Context, cwd string, limit int) ([]Session, error) {
	return r.ListLiveRootsByCWDOldestPage(ctx, cwd, limit, 0)
}

// ListLiveRootsByCWDOldestPage は古い順の保持中ルートを offset 付きで 1 ページ分返す。
//
// 押し出し候補の選定で、実行中セッションをスキップしながら必要件数まで
// ページを進めるために使う。limit が 0 以下なら上限なし（offset のみ効く）。
// 並びと絞り込みは ListLiveRootsByCWDOldest と同じ。
func (r *Sessions) ListLiveRootsByCWDOldestPage(ctx context.Context, cwd string, limit, offset int) ([]Session, error) {
	if offset < 0 {
		offset = 0
	}
	query := "SELECT " + sessionColumns + " FROM sessions" +
		" WHERE kind = ? AND ephemeral = 0 AND deleted_at IS NULL AND cwd = ?" +
		" ORDER BY updated_at ASC, id ASC"
	args := []any{KindRoot, cwd}
	capacity := 0
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
		capacity = limit
	} else if offset > 0 {
		// 上限なしで続きから取る場合は LIMIT -1（無制限）でオフセットを効かせる。
		query += " LIMIT -1 OFFSET ?"
		args = append(args, offset)
	}
	return queryAll(ctx, r.db, "セッション", query, args, capacity, scanSession)
}

// Tree は id とその子孫の ID を親→子の順で返す。削除済みも含む。
//
// 物理削除の前に、消えるディレクトリを列挙するために使う。DELETE の CASCADE は
// 行だけを消すため、子のディレクトリを別に消す必要がある。
func (r *Sessions) Tree(ctx context.Context, id string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`WITH RECURSIVE tree(id) AS (
		   SELECT id FROM sessions WHERE id = ?
		   UNION
		   SELECT s.id FROM sessions s JOIN tree t ON s.parent_id = t.id
		 )
		 SELECT id FROM tree`, id)
	if err != nil {
		return nil, fmt.Errorf("セッションの子孫の取得に失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			return nil, scanError(err)
		}
		ids = append(ids, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("セッションの子孫の取得に失敗しました: %w", err)
	}
	return ids, nil
}

// Delete はセッションを物理削除する。
//
// turns / messages / attachments / subagent_runs と子セッションは外部キーの
// ON DELETE CASCADE で消える（foreign_keys(1) が前提）。対象が無ければ ErrNotFound。
func (r *Sessions) Delete(ctx context.Context, id string) error {
	return execUpdate(ctx, r.db, "セッションの物理削除", "DELETE FROM sessions WHERE id = ?", id)
}

// scanSession は 1 行を Session へ変換する。
func scanSession(row scanner) (Session, error) {
	var (
		session      Session
		title        sql.NullString
		parentID     sql.NullString
		parentTurnID sql.NullString
		preset       sql.NullString
		hash         sql.NullString
		createdAt    string
		updatedAt    string
		deletedAt    sql.NullString
		ephemeral    int
	)
	if err := row.Scan(&session.ID, &session.CWD, &title, &session.Provider, &session.Model,
		&session.Kind, &parentID, &parentTurnID, &preset, &hash, &ephemeral,
		&createdAt, &updatedAt, &deletedAt); err != nil {
		return Session{}, scanError(err)
	}
	var err error
	session.Title = stringPtr(title)
	session.ParentID = stringPtr(parentID)
	session.ParentTurnID = stringPtr(parentTurnID)
	session.Preset = stringPtr(preset)
	session.TranscriptSHA256 = stringPtr(hash)
	session.Ephemeral = ephemeral != 0
	if session.CreatedAt, err = db.ParseTime(createdAt); err != nil {
		return Session{}, err
	}
	if session.UpdatedAt, err = db.ParseTime(updatedAt); err != nil {
		return Session{}, err
	}
	if deletedAt.Valid {
		parsed, err := db.ParseTime(deletedAt.String)
		if err != nil {
			return Session{}, err
		}
		session.DeletedAt = &parsed
	}
	return session, nil
}

// formatTimePtr は *time.Time を DB の NULL 可文字列へ変換する。
func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return db.FormatTime(*t)
}
