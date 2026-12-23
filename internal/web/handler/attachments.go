package handler

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/repository"
	"freeman/internal/web/chat"
)

// 添付アップロードの受け付け設定。
const (
	// attachmentFormKey は multipart のフィールド名（§4.14）。
	attachmentFormKey = "attachments[]"
	// attachmentFormAlias は attachments[] 以外の受け付け名。
	attachmentFormAlias = "attachments"
	// attachmentFormMemory は multipart のうちメモリに保持する上限。
	attachmentFormMemory = 1 << 20
)

// 添付の利用者向けメッセージ。
const (
	// msgAttachmentRequestTooLarge は本文が上限（既定 4 MiB）を超えたときの文言。
	msgAttachmentRequestTooLarge = "添付のリクエストサイズが大きすぎます。ファイルを分けて再試行してください。"
	// msgAttachmentInvalidRequest は multipart を解析できないときの文言。
	msgAttachmentInvalidRequest = "添付の送信内容が不正です。ファイルを選び直してください。"
	// msgAttachmentMissing はファイルが 1 件も無いときの文言。
	msgAttachmentMissing = "添付ファイルを選択してください。"
)

// attachmentJSON はアップロード応答の添付 1 件。
type attachmentJSON struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Filename  string `json:"filename"`
	MIME      string `json:"mime"`
	SizeBytes int64  `json:"size_bytes"`
	Width     *int   `json:"width,omitempty"`
	Height    *int   `json:"height,omitempty"`
}

// attachmentsResponse は POST /sessions/:id/attachments の応答。
//
// 1 リクエストで複数の `attachments[]` を受け付けるため、添付 ID は配列で返す。
type attachmentsResponse struct {
	Attachments []attachmentJSON `json:"attachments"`
}

// Attachments は添付のアップロードと表示を扱う。
type Attachments struct {
	service *chat.Service
}

// NewAttachments は Attachments ハンドラを生成する。
func NewAttachments(service *chat.Service) *Attachments {
	return &Attachments{service: service}
}

// Upload は multipart の attachments[] を検証して保存し、添付 ID を返す。
//
// 本文上限（4 MiB）は BodyLimit ミドルウェアが適用し、1 ファイルの上限（2 MiB）と
// 拡張子・magic bytes・デコード検証は internal/attachment が行う（R-WEB-12）。
// 複数ファイルの途中で拒否した場合は、それまでの添付をサービス層で巻き戻す。
// 拒否はすべて 422 と日本語の文言で返す。
func (h *Attachments) Upload(c *echo.Context) error {
	request := c.Request()
	if err := request.ParseMultipartForm(attachmentFormMemory); err != nil {
		return attachmentParseError(err)
	}
	files := request.MultipartForm.File[attachmentFormKey]
	if len(files) == 0 {
		files = request.MultipartForm.File[attachmentFormAlias]
	}
	if len(files) == 0 {
		return apperrValidationKey("attachments.error.no_file_selected", msgAttachmentMissing)
	}

	rows, err := h.service.UploadAttachments(c.Request().Context(), c.Param("id"), files)
	if err != nil {
		return err
	}
	uploaded := make([]attachmentJSON, 0, len(rows))
	for _, row := range rows {
		uploaded = append(uploaded, attachmentResponseOf(row))
	}
	return c.JSON(http.StatusOK, attachmentsResponse{Attachments: uploaded})
}

// Show は添付原本を検証済みの MIME タイプで返す（R-WEB-16）。
//
// X-Content-Type-Options: nosniff を付け、Content-Type は保存時に検証した MIME だけを
// 使う。存在しない・削除済み・他セッションの添付は 404 にし、存在を漏らさない。
func (h *Attachments) Show(c *echo.Context) error {
	meta, content, err := h.service.Attachment(c.Request().Context(), c.Param("id"))
	if err != nil {
		return err
	}
	c.Response().Header().Set("X-Content-Type-Options", "nosniff")
	c.Response().Header().Set("Cache-Control", "private, max-age=600")
	return c.Blob(http.StatusOK, meta.MIME, content)
}

// attachmentParseError は multipart 解析の失敗を 422 の日本語エラーへ変換する。
func attachmentParseError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return apperrKey(apperr.KindValidation, "attachments.error.too_large", msgAttachmentRequestTooLarge, err)
	}
	return apperrKey(apperr.KindValidation, "attachments.error.invalid_content", msgAttachmentInvalidRequest, err)
}

// attachmentResponseOf は DB の行を応答用へ変換する。
func attachmentResponseOf(row repository.Attachment) attachmentJSON {
	return attachmentJSON{
		ID:        row.ID,
		Kind:      row.Kind,
		Filename:  row.Filename,
		MIME:      row.MIME,
		SizeBytes: row.SizeBytes,
		Width:     row.Width,
		Height:    row.Height,
	}
}
