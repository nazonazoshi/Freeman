package chat

import (
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"path/filepath"
	"time"

	"uuid"

	"freeman/internal/apperr"
	"freeman/internal/attachment"
	"freeman/internal/repository"
)

// 添付の利用者向けメッセージ。
const (
	// msgAttachmentNotFound は添付が存在しない・削除済み・他セッションのときの文言。
	// 他セッションの添付も区別せず 404 にする（列挙・推測を防ぐ）。
	msgAttachmentNotFound = "添付が見つかりません。"
	// msgAttachmentMissing はアップロードにファイルが無いときの文言。
	msgAttachmentMissing = "添付ファイルを選択してください。"
)

// attachmentResolver は attachment.Resolver を repository で実装する。
//
// provider パッケージに DB 依存を持たせないため、メタの解決はこの層で行う。
type attachmentResolver struct {
	repos *repository.Repos
}

// Attachment は添付メタを引く。存在しなければ attachment.ErrNotFound を返す。
func (r attachmentResolver) Attachment(ctx context.Context, id string) (*attachment.Meta, error) {
	row, err := r.repos.Attachments.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, attachment.ErrNotFound
		}
		return nil, err
	}
	meta := metaOf(*row)
	return &meta, nil
}

// metaOf は DB の行を添付メタへ変換する。
func metaOf(row repository.Attachment) attachment.Meta {
	return attachment.Meta{
		ID:         row.ID,
		SessionID:  row.SessionID,
		Kind:       row.Kind,
		Filename:   row.Filename,
		MIME:       row.MIME,
		SizeBytes:  row.SizeBytes,
		SHA256:     row.SHA256,
		Width:      row.Width,
		Height:     row.Height,
		StorageKey: row.StorageKey,
	}
}

// expander はセッションの添付原本を送信直前に展開する Expander を返す。
func (s *Service) expander() *attachment.Expander {
	return attachment.NewExpander(s.sessions.SessionsRoot(), attachmentResolver{repos: s.repos})
}

// UploadAttachments は 1 リクエスト分の添付を検証・保存し、attachments へメタを登録する。
//
// 添付 ID は推測困難な UUID とし、URL から他の添付を列挙できないようにする（§5）。
// 途中で失敗した場合は作成済みのメタと原本を削除してから返す（孤児を残さない）。
// 拒否は apperr.KindValidation（422）と日本語の文言で返す。
func (s *Service) UploadAttachments(
	ctx context.Context, sessionID string, files []*multipart.FileHeader,
) ([]repository.Attachment, error) {
	if err := s.requireWritable(ctx, sessionID); err != nil {
		return nil, err
	}
	record, err := s.repos.Sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
		}
		return nil, err
	}
	if record.DeletedAt != nil {
		return nil, apperr.New(apperr.KindNotFound, msgSessionTrashed, nil)
	}
	if len(files) == 0 {
		return nil, apperr.New(apperr.KindValidation, msgAttachmentMissing, nil)
	}

	// 予算はリクエスト単位で持ち、同梱された画像の総画素数を制限する（§4.14）。
	intake := s.intake(sessionID)
	budget := attachment.NewPixelBudget()
	rows := make([]repository.Attachment, 0, len(files))
	for _, file := range files {
		row, uploadErr := s.uploadAttachment(ctx, sessionID, intake, budget, file)
		if uploadErr != nil {
			return nil, errors.Join(uploadErr, s.rollbackAttachments(ctx, rows))
		}
		rows = append(rows, *row)
	}
	return rows, nil
}

// uploadAttachment は 1 ファイルを検証・保存し、attachments へメタを登録する。
func (s *Service) uploadAttachment(
	ctx context.Context, sessionID string, intake *attachment.Intake,
	budget *attachment.PixelBudget, file *multipart.FileHeader,
) (*repository.Attachment, error) {
	if file == nil {
		return nil, apperr.New(apperr.KindValidation, msgAttachmentMissing, nil)
	}
	stored, err := intake.Store(file, budget)
	if err != nil {
		return nil, attachmentError(err)
	}
	id := newAttachmentID()
	row := repository.Attachment{
		ID:         id,
		SessionID:  sessionID,
		Kind:       stored.Kind,
		Filename:   stored.Filename,
		MIME:       stored.MIME,
		SizeBytes:  stored.SizeBytes,
		SHA256:     stored.SHA256,
		Width:      stored.Width,
		Height:     stored.Height,
		StorageKey: stored.StorageKey,
		CreatedAt:  time.Now(),
	}
	if err := s.repos.Attachments.Create(ctx, row); err != nil {
		intake.DeleteFile(stored.StorageKey)
		return nil, err
	}
	return &row, nil
}

// rollbackAttachments は作成済みの添付（メタと原本）を削除する。
//
// 部分失敗したリクエストの巻き戻し用。メタを先に消して、参照できない原本が
// 残っても画面に出ないようにする。
func (s *Service) rollbackAttachments(ctx context.Context, rows []repository.Attachment) error {
	var failures []error
	for _, row := range rows {
		if err := s.repos.Attachments.Delete(ctx, row.ID); err != nil {
			failures = append(failures, err)
		}
		if !s.intake(row.SessionID).DeleteFile(row.StorageKey) {
			failures = append(failures, fmt.Errorf("添付原本の削除に失敗しました: %s", row.ID))
		}
	}
	return errors.Join(failures...)
}

// Attachment は表示用に添付メタと原本を返す。
//
// 存在しない・削除済みセッション・原本を読めない添付はすべて 404 にし、
// 他セッションの添付の存在を漏らさない（R-WEB-16）。
func (s *Service) Attachment(ctx context.Context, id string) (*attachment.Meta, []byte, error) {
	row, err := s.repos.Attachments.Get(ctx, id)
	if err != nil {
		return nil, nil, notFound(err)
	}
	record, err := s.repos.Sessions.Get(ctx, row.SessionID)
	if err != nil {
		return nil, nil, notFound(err)
	}
	if record.DeletedAt != nil || record.Ephemeral {
		return nil, nil, notFound(nil)
	}
	content, err := s.intake(row.SessionID).ReadBinary(row.StorageKey)
	if err != nil {
		return nil, nil, notFound(err)
	}
	meta := metaOf(*row)
	return &meta, content, nil
}

// Attachments はセッションの添付を UI 表示用に返す。
func (s *Service) Attachments(ctx context.Context, sessionID string) ([]repository.Attachment, error) {
	if err := s.requireVisibleSession(ctx, sessionID); err != nil {
		return nil, err
	}
	return s.repos.Attachments.ListBySession(ctx, sessionID)
}

// resolveAttachments はターン開始時に添付 ID をメタへ解決する。
// 他セッションの添付と存在しない添付は 404 にする。重複 ID は 1 つに畳む。
func (s *Service) resolveAttachments(
	ctx context.Context, sessionID string, ids []string,
) ([]attachment.Meta, error) {
	metas := make([]attachment.Meta, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		row, err := s.repos.Attachments.Get(ctx, id)
		if err != nil {
			return nil, notFound(err)
		}
		if row.SessionID != sessionID {
			return nil, notFound(nil)
		}
		metas = append(metas, metaOf(*row))
	}
	return metas, nil
}

// intake はセッションの添付保存先を指す Intake を返す。
func (s *Service) intake(sessionID string) *attachment.Intake {
	return attachment.NewIntake(
		filepath.Join(s.sessions.SessionDir(sessionID), attachment.DirectoryName),
		int64(s.cfg.Limits.AttachmentMaxBytes))
}

// attachmentError は添付の拒否を 422 の日本語エラーへ変換する。
func attachmentError(err error) error {
	if message, ok := attachment.Message(err); ok {
		return apperr.New(apperr.KindValidation, message, nil)
	}
	return err
}

// notFound は添付が見つからないことを 404 にする。
func notFound(err error) error {
	return apperr.New(apperr.KindNotFound, msgAttachmentNotFound, err)
}

// newAttachmentID は推測困難な UUID（v4）の添付 ID を採番する。
func newAttachmentID() string {
	return uuid.New().String()
}
