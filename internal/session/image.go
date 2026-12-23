package session

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"freeman/internal/attachment"
	"freeman/internal/repository"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// normalizeAssistantImages は assistant メッセージの data URL 画像を添付へ取り込む。
//
// transcript には attachment://<id> だけを残す（R-ATT-1）。対象は assistant だけに限定し、
// 過去のセッションで user メッセージに書かれた data URL は変更しない。
func (s *Session) normalizeAssistantImages(
	ctx context.Context, messages []transcript.Message,
) ([]transcript.Message, bool, error) {
	if len(messages) == 0 {
		return messages, false, nil
	}
	intake := attachment.NewIntake(filepath.Join(s.dir, attachment.DirectoryName), s.maxAttachmentBytes)
	budget := attachment.NewPixelBudget()
	changed := false
	var notes []string
	out := make([]transcript.Message, 0, len(messages))

	for _, message := range messages {
		if message.Role != transcript.RoleAssistant {
			out = append(out, message)
			continue
		}
		parts := message.Content.Parts()
		if parts == nil {
			out = append(out, message)
			continue
		}
		replaced := false
		kept := make([]transcript.Part, 0, len(parts))
		for _, part := range parts {
			if part.Type != "image_url" || part.ImageURL == nil {
				kept = append(kept, part)
				continue
			}
			url := part.ImageURL.URL
			if strings.HasPrefix(url, transcript.AttachmentScheme) {
				if _, ok := attachment.ReferenceID(url); ok {
					kept = append(kept, part)
					continue
				}
				replaced = true
				notes = append(notes, "[harness] 画像の参照が不正です（取り込みませんでした）。")
				continue
			}
			replaced = true
			if !strings.HasPrefix(url, "data:") {
				notes = append(notes, "[harness] 画像は data URL で指定してください（取り込みませんでした）。")
				continue
			}
			id, err := s.storeDataURLImage(ctx, intake, budget, part.ImageURL)
			if err != nil {
				reason, rejected := attachment.Message(err)
				if !rejected {
					return nil, false, err
				}
				notes = append(notes, fmt.Sprintf("[harness] 画像を取り込めませんでした（%s）。", reason))
				continue
			}
			kept = append(kept, transcript.Part{
				Type: "image_url",
				ImageURL: &transcript.ImageURL{
					URL:    transcript.AttachmentScheme + id,
					Detail: part.ImageURL.Detail,
				},
			})
		}
		if !replaced {
			out = append(out, message)
			continue
		}
		changed = true
		if len(kept) == 0 {
			// 画像だけの assistant は落とす。ツール呼び出しがあれば空の本文で残す。
			if len(message.ToolCalls) == 0 {
				continue
			}
			message.Content = transcript.TextContent("")
		} else {
			message.Content = transcript.PartsContent(kept...)
		}
		out = append(out, message)
	}

	for _, note := range notes {
		out = append(out, transcript.Message{
			Role:    transcript.RoleUser,
			Content: transcript.TextContent(note),
		})
	}
	return out, changed, nil
}

// storeDataURLImage は data URL を検証して添付へ保存し、添付 ID を返す。
func (s *Session) storeDataURLImage(
	ctx context.Context, intake *attachment.Intake, budget *attachment.PixelBudget,
	imageURL *transcript.ImageURL,
) (string, error) {
	mimeType, content, err := attachment.ParseDataURL(imageURL.URL)
	if err != nil {
		return "", err
	}
	filename, ok := attachment.DataURLFilename(mimeType, content)
	if !ok {
		return "", fmt.Errorf("画像の形式を確認できませんでした: %s", mimeType)
	}
	stored, err := intake.StoreBytes(filename, content, budget)
	if err != nil {
		return "", err
	}
	id := newAttachmentID()
	row := repository.Attachment{
		ID:         id,
		SessionID:  s.id,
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
		return "", err
	}
	return id, nil
}

// StoreToolImages はツールが返した画像を添付として保存し、表示用メタと参照 ID を返す。
//
// 検証に落ちた画像は捨て、保存済みの画像だけを返す。1 件も保存できなくても
// ツールの本文は壊さないため、エラーではなく件数 0 として扱う。
// 画素数予算は呼び出し単位で共有する。
func (s *Session) StoreToolImages(ctx context.Context, images []tool.Image) ([]repository.Attachment, error) {
	if len(images) == 0 {
		return nil, nil
	}
	intake := attachment.NewIntake(filepath.Join(s.dir, attachment.DirectoryName), s.maxAttachmentBytes)
	budget := attachment.NewPixelBudget()
	out := make([]repository.Attachment, 0, len(images))
	for _, image := range images {
		if len(image.Data) == 0 {
			continue
		}
		filename, ok := attachment.DataURLFilename(image.MIMEType, image.Data)
		if !ok {
			continue
		}
		stored, err := intake.StoreBytes(filename, image.Data, budget)
		if err != nil {
			if _, rejected := attachment.Message(err); rejected {
				continue
			}
			return nil, err
		}
		row := repository.Attachment{
			ID:         newAttachmentID(),
			SessionID:  s.id,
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
		out = append(out, row)
	}
	return out, nil
}
