package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"freeman/internal/db"
)

// attachmentColumns は SELECT する列。
const attachmentColumns = `id, session_id, message_id, kind, filename, mime, size_bytes,
	sha256, width, height, storage_key, created_at`

// Attachment は attachments テーブルの 1 行。
type Attachment struct {
	ID         string
	SessionID  string
	MessageID  *int64
	Kind       string
	Filename   string
	MIME       string
	SizeBytes  int64
	SHA256     string
	Width      *int
	Height     *int
	StorageKey string
	CreatedAt  time.Time
}

// Attachments は attachments テーブルへの読み書きを担う。
type Attachments struct {
	db Execer
}

// Create は添付メタを 1 行挿入する。
func (r *Attachments) Create(ctx context.Context, in Attachment) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO attachments (id, session_id, message_id, kind, filename, mime, size_bytes,
		                          sha256, width, height, storage_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.SessionID, value(in.MessageID), in.Kind, in.Filename, in.MIME, in.SizeBytes,
		in.SHA256, value(in.Width), value(in.Height), in.StorageKey, db.FormatTime(in.CreatedAt))
	if err != nil {
		return fmt.Errorf("添付の作成に失敗しました: %w", err)
	}
	return nil
}

// Get は添付を 1 件返す。存在しなければ ErrNotFound。
func (r *Attachments) Get(ctx context.Context, id string) (*Attachment, error) {
	attachment, err := scanAttachment(r.db.QueryRowContext(ctx,
		"SELECT "+attachmentColumns+" FROM attachments WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	return &attachment, nil
}

// ListBySession はセッションの添付を作成順に返す。
func (r *Attachments) ListBySession(ctx context.Context, sessionID string) ([]Attachment, error) {
	return queryAll(ctx, r.db, "添付",
		"SELECT "+attachmentColumns+" FROM attachments WHERE session_id = ? ORDER BY created_at, id",
		[]any{sessionID}, 0, scanAttachment)
}

// SetMessageID は添付をメッセージへ再対応付けする。他セッションの添付は変更しない。
func (r *Attachments) SetMessageID(ctx context.Context, id, sessionID string, messageID int64) error {
	if _, err := r.db.ExecContext(ctx,
		"UPDATE attachments SET message_id = ? WHERE id = ? AND session_id = ?",
		messageID, id, sessionID); err != nil {
		return fmt.Errorf("添付のメッセージ対応付けに失敗しました: %w", err)
	}
	return nil
}

// Delete は添付メタを 1 行削除する。存在しない場合は成功として扱う。
func (r *Attachments) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, "DELETE FROM attachments WHERE id = ?", id); err != nil {
		return fmt.Errorf("添付の削除に失敗しました: %w", err)
	}
	return nil
}

// scanAttachment は 1 行を Attachment へ変換する。
func scanAttachment(row scanner) (Attachment, error) {
	var (
		attachment Attachment
		messageID  sql.NullInt64
		width      sql.NullInt64
		height     sql.NullInt64
		createdAt  string
	)
	if err := row.Scan(&attachment.ID, &attachment.SessionID, &messageID, &attachment.Kind,
		&attachment.Filename, &attachment.MIME, &attachment.SizeBytes, &attachment.SHA256,
		&width, &height, &attachment.StorageKey, &createdAt); err != nil {
		return Attachment{}, scanError(err)
	}
	attachment.MessageID = int64Ptr(messageID)
	attachment.Width = intPtr(width)
	attachment.Height = intPtr(height)
	parsed, err := db.ParseTime(createdAt)
	if err != nil {
		return Attachment{}, err
	}
	attachment.CreatedAt = parsed
	return attachment, nil
}
