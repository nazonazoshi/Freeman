package handler

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/basepath"
	"freeman/internal/i18n"
	"freeman/internal/logx"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/web/chat"
	"freeman/internal/web/sse"
)

//go:embed api_openapi.json
var apiOpenAPI []byte

//go:embed api_guide.md
var apiGuide []byte

// apiBodyLimit は API JSON 本文の上限（既存ターン送信ハンドラに合わせる）。
const apiBodyLimit = 1 << 20

// wait の上限秒数（§4.5）。
const apiWaitMaxSeconds = 55.0

// waitPollInterval はロングポーリングで再取得する間隔。
const apiWaitPollInterval = 200 * time.Millisecond

// API は非同期 HTTP API ハンドラ（M2: セッション・ターンの読み書き）。
type API struct {
	basePath string
	service  *chat.Service
	logger   *slog.Logger
}

// NewAPI は API ハンドラを生成する。トークンの有無は Service の現在の有効値で判定する。
func NewAPI(basePath string, service *chat.Service, logger *slog.Logger) *API {
	return &API{
		basePath: basePath,
		service:  service,
		logger:   logx.Or(logger),
	}
}

// Discovery は GET /api/v1 と GET /api/v1/ のディスカバリを返す。
func (h *API) Discovery(c *echo.Context) error {
	features := []string{}
	if h.service.APITokenConfigured() {
		features = []string{"discovery", "sessions", "turns", "sse", "idempotency", "followup", "inject"}
	}
	return c.JSON(http.StatusOK, map[string]any{
		"name":        "freeman",
		"api_version": "1",
		"features":    features,
		"links": map[string]string{
			"openapi":  basepath.Join(h.basePath, "/api/v1/openapi.json"),
			"guide":    basepath.Join(h.basePath, "/api/v1/guide.md"),
			"sessions": basepath.Join(h.basePath, "/api/v1/sessions"),
			"models":   basepath.Join(h.basePath, "/api/v1/models"),
		},
	})
}

// OpenAPI は GET /api/v1/openapi.json の仕様を返す。
func (h *API) OpenAPI(c *echo.Context) error {
	return c.Blob(http.StatusOK, echo.MIMEApplicationJSON, apiOpenAPI)
}

// Guide は GET /api/v1/guide.md のガイドを返す。
func (h *API) Guide(c *echo.Context) error {
	return c.Blob(http.StatusOK, "text/markdown; charset=utf-8", apiGuide)
}

// NotFound は API グループ内の未登録パス・メソッド不一致を {error, code} JSON で返す。
// Echo のデフォルト 404（平文）ではなく API のエラー形式に寄せる（§4.10）。
func (h *API) NotFound(c *echo.Context) error {
	return apperrKey(apperr.KindNotFound, "api.error.not_found", "要求されたリソースが見つかりません。", nil)
}

// Models は GET /api/v1/models を返す（キー・環境変数名を含まない専用 DTO）。
func (h *API) Models(c *echo.Context) error {
	return c.JSON(http.StatusOK, modelsResponseFrom(h.service.Profiles()))
}

// eventsURL はターンイベントの絶対パスを作る。
func (h *API) eventsURL(turnID string) string {
	return basepath.Join(h.basePath, "/api/v1/turns/"+turnID+"/events")
}

// decodeBody は 1MiB 上限で JSON 本文を読む。超過は 413、不正は 422。
func decodeBody(c *echo.Context, v any, locales ...i18n.Locale) error {
	return decodeJSONBody(c, v, "turns.error.invalid_body", msgInvalidTurnBody, localeOf(locales...))
}

// decodeJSONBody は 1MiB 上限で JSON 本文を読み、失敗時に invalidMsg で 422 を返す。
// key は現在ロケールで文言を引くための翻訳キー。
func decodeJSONBody(c *echo.Context, v any, key, invalidMsg string, locale i18n.Locale) error {
	data, err := io.ReadAll(io.LimitReader(c.Request().Body, apiBodyLimit+1))
	if err != nil {
		return apperrKey(apperr.KindValidation, key, invalidMsg, err)
	}
	if len(data) > apiBodyLimit {
		return echo.NewHTTPError(http.StatusRequestEntityTooLarge, localized(locale, "api.error.too_large", "リクエストが大きすぎます。"))
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return apperrKey(apperr.KindValidation, key, invalidMsg, err)
	}
	return nil
}

// createSessionRequest は POST /api/v1/sessions の本文。
type createSessionRequest struct {
	CWD      string `json:"cwd"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Message  string `json:"message"`
}

// CreateSession は POST /api/v1/sessions（§4.4）。
//
// Idempotency-Key があれば同じキー・同じ本文の再送に同じセッション（とターン）を返す（§4.9）。
func (h *API) CreateSession(c *echo.Context) error {
	var body createSessionRequest
	if err := decodeBody(c, &body, h.service.Locale()); err != nil {
		return err
	}
	if strings.TrimSpace(body.CWD) == "" {
		return apperrKey(apperr.KindValidation, "api.error.cwd_required", "cwdを入力してください。", nil)
	}
	ctx := c.Request().Context()
	hash := chat.RequestHash("create", body.CWD, body.Provider, body.Model, body.Message)
	record, _, err := h.service.DoIdempotent(ctx, "create_session",
		c.Request().Header.Get(idempotencyKeyHeader), hash,
		func(ctx context.Context, existing *repository.Idempotency) (repository.Idempotency, error) {
			return h.createSession(ctx, body, existing)
		})
	if err != nil {
		// ターン開始失敗時は session_id を付けて再送可能にする（§4.4）。
		if record.SessionID != nil {
			return h.writeErrorWithSession(c, err, *record.SessionID)
		}
		return err
	}
	sessionID := ""
	if record.SessionID != nil {
		sessionID = *record.SessionID
	}
	snap, err := h.service.APISnapshotFor(ctx, sessionID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body.Message) == "" {
		return c.JSON(http.StatusCreated, snapshotDTOFrom(snap, h.eventsURL))
	}
	// 再送時は保存済みのターンを使い、新しいターンを増やさない。
	if record.TurnID == nil {
		return apperrKey(apperr.KindConflict, "api.error.turn_not_started", "ターンが開始されていません。", nil)
	}
	turn, err := h.service.APITurn(ctx, *record.TurnID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, createSessionResponse{
		Session: snapshotDTOFrom(snap, h.eventsURL),
		Turn:    turnDTOFrom(turn, h.eventsURL(turn.ID)),
	})
}

// idempotencyKeyHeader は冪等キーのヘッダ名（§4.9）。
const idempotencyKeyHeader = "Idempotency-Key"

// createSession はセッション（と最初のターン）を作り、結果 ID を冪等行へ詰める。
//
// existing が session_created の再送なら、セッションは作らずターン開始だけを再試行する（§5.5）。
func (h *API) createSession(
	ctx context.Context, body createSessionRequest, existing *repository.Idempotency,
) (repository.Idempotency, error) {
	var record repository.Idempotency
	sessionID := ""
	if existing != nil && existing.SessionID != nil {
		sessionID = *existing.SessionID
		record.SessionID = existing.SessionID
	} else {
		sess, err := h.service.CreateSession(ctx, chat.CreateSessionInput{
			CWD: body.CWD, Provider: body.Provider, Model: body.Model,
		})
		if err != nil {
			return record, err
		}
		sessionID = sess.ID()
		record.SessionID = &sessionID
	}
	record.Status = repository.IdempotencyDone
	if strings.TrimSpace(body.Message) == "" {
		return record, nil
	}
	started, err := h.service.StartWithAttachments(ctx, sessionID, body.Message, nil)
	if err != nil {
		return record, err
	}
	turnID := started.Turn.ID
	record.TurnID = &turnID
	return record, nil
}

// writeErrorWithSession は {error, code, session_id} を書き、nil を返す。
func (h *API) writeErrorWithSession(c *echo.Context, err error, sessionID string) error {
	status, message := errorStatus(err, h.service.Locale())
	body, marshalErr := json.Marshal(struct {
		Error     string `json:"error"`
		Code      string `json:"code,omitempty"`
		SessionID string `json:"session_id"`
	}{Error: message, Code: apiErrCode(err, status, message), SessionID: sessionID})
	if marshalErr != nil {
		body, _ = json.Marshal(struct {
			Error string `json:"error"`
		}{Error: i18n.T(h.service.Locale(), "error.internal", nil)})
		status = http.StatusInternalServerError
	}
	return c.JSONBlob(status, body)
}

// ListSessions は GET /api/v1/sessions（§4.5 一覧）。
func (h *API) ListSessions(c *echo.Context) error {
	limit, err := parseLimitParam(c.QueryParam("limit"), 50, 200, h.service.Locale())
	if err != nil {
		return err
	}
	var cursor *repository.SessionCursor
	if raw := c.QueryParam("cursor"); raw != "" {
		decoded, decErr := repository.DecodeSessionCursor(raw)
		if decErr != nil {
			return apperrKey(apperr.KindValidation, "api.error.invalid_cursor", "カーソルが不正です。", decErr)
		}
		cursor = &decoded
	}
	rows, next, err := h.service.APIListSessions(c.Request().Context(), limit, cursor)
	if err != nil {
		return err
	}
	sessions := make([]sessionRowDTO, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, rowDTOFrom(row))
	}
	var nextCursor *string
	if next != nil {
		encoded := repository.EncodeSessionCursor(*next)
		nextCursor = &encoded
	}
	return c.JSON(http.StatusOK, sessionListResponse{Sessions: sessions, NextCursor: nextCursor})
}

// parseLimitParam は limit を検証する。空なら既定、超過は上限へ丸め、非数値/1未満は 422。
func parseLimitParam(raw string, def, max int, locales ...i18n.Locale) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, apperrKey(apperr.KindValidation, "api.error.invalid_limit", "limitが不正です。", nil)
	}
	if n > max {
		return max, nil
	}
	return n, nil
}

// ShowSession は GET /api/v1/sessions/{id}（§4.5、ETag / wait）。
//
// wait と ETag の優先順位は wait 優先（コーディネータ決定）。
// 手順: 初回指紋で snapshot を作る。wait>0 なら 200ms 間隔で再取得し指紋が変わるか
// deadlines（上限 55 秒）まで待つ。変化したら 200。変化せずタイムアウトした場合は
// その時点で If-None-Match が現指紋と一致すれば 304、しなければ 200。
// wait=0 時は従来通り ETag 一致で即 304。
func (h *API) ShowSession(c *echo.Context) error {
	ctx := c.Request().Context()
	wait, err := parseWaitParam(c.QueryParam("wait"), h.service.Locale())
	if err != nil {
		return err
	}
	ifNoneMatch := c.Request().Header.Get("If-None-Match")

	snap, err := h.service.APISnapshotFor(ctx, c.Param("id"))
	if err != nil {
		return err
	}
	dto := snapshotDTOFrom(snap, h.eventsURL)
	etag, _ := snapshotETag(dto)

	if wait <= 0 {
		if etag != "" && ifNoneMatchMatches(ifNoneMatch, etag) {
			c.Response().Header().Set("ETag", etag)
			return c.NoContent(http.StatusNotModified)
		}
		c.Response().Header().Set("ETag", etag)
		return c.JSON(http.StatusOK, dto)
	}

	deadline := time.Now().Add(wait)
	timer := time.NewTimer(apiWaitPollInterval)
	defer timer.Stop()
	for {
		// 200ms 間隔で再取得し、指紋が変わったらすぐ返す（変化検知）。
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		nextSnap, snapErr := h.service.APISnapshotFor(ctx, c.Param("id"))
		if snapErr != nil {
			return snapErr
		}
		nextDTO := snapshotDTOFrom(nextSnap, h.eventsURL)
		nextETag, _ := snapshotETag(nextDTO)
		if nextETag != etag {
			c.Response().Header().Set("ETag", nextETag)
			return c.JSON(http.StatusOK, nextDTO)
		}
		if !time.Now().Before(deadline) {
			// タイムアウトで変化なし: If-None-Match が現指紋と一致すれば 304。
			if nextETag != "" && ifNoneMatchMatches(ifNoneMatch, nextETag) {
				c.Response().Header().Set("ETag", nextETag)
				return c.NoContent(http.StatusNotModified)
			}
			c.Response().Header().Set("ETag", nextETag)
			return c.JSON(http.StatusOK, nextDTO)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(apiWaitPollInterval)
	}
}

// parseWaitParam は wait（秒）を検証する。非数値/負数は 422、55 超過は 55 へ丸める。
func parseWaitParam(raw string, locales ...i18n.Locale) (time.Duration, error) {
	if raw == "" {
		return 0, nil
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, apperrKey(apperr.KindValidation, "api.error.invalid_wait", "waitが不正です。", nil)
	}
	if seconds > apiWaitMaxSeconds {
		seconds = apiWaitMaxSeconds
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// ifNoneMatchMatches は If-None-Match が ETag に一致するか判定する（弱い比較・* 対応）。
func ifNoneMatchMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	for part := range strings.SplitSeq(header, ",") {
		candidate := strings.TrimSpace(part)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

// ListMessages は GET /api/v1/sessions/{id}/messages（§4.5、生テキスト）。
func (h *API) ListMessages(c *echo.Context) error {
	ctx := c.Request().Context()
	sessionID := c.Param("id")
	if _, err := h.service.APISnapshotFor(ctx, sessionID); err != nil {
		return err
	}
	// seq は 0 始まりなので、未指定時は -1 として先頭メッセージも返す。
	afterSeq := -1
	if raw := c.QueryParam("after_seq"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return apperrKey(apperr.KindValidation, "api.error.invalid_after_seq", "after_seqが不正です。", nil)
		}
		afterSeq = n
	}
	limit, err := parseLimitParam(c.QueryParam("limit"), 100, 500, h.service.Locale())
	if err != nil {
		return err
	}
	messages, err := h.service.Messages(ctx, sessionID)
	if err != nil {
		return err
	}
	out := make([]messageDTO, 0)
	for _, m := range messages {
		if m.Seq <= afterSeq {
			continue
		}
		out = append(out, messageDTOFrom(m))
		if len(out) >= limit {
			break
		}
	}
	return c.JSON(http.StatusOK, messageListResponse{Messages: out})
}

// sendMessageRequest は POST /api/v1/sessions/{id}/messages の本文（§4.6）。
type sendMessageRequest struct {
	Text        string   `json:"text"`
	Attachments []string `json:"attachments"`
	InjectID    string   `json:"inject_id,omitempty"`
	Mode        string   `json:"mode"`
}

// SendMessage は POST /api/v1/sessions/{id}/messages（§4.6、start/followup/inject）。
func (h *API) SendMessage(c *echo.Context) error {
	var body sendMessageRequest
	if err := decodeBody(c, &body, h.service.Locale()); err != nil {
		return err
	}
	ctx := c.Request().Context()
	sessionID := c.Param("id")
	mode := body.Mode
	if mode == "" {
		mode = "start"
	}
	switch mode {
	case "start":
		// Idempotency-Key があれば同じキー・同じ本文の再送でターンを増やさない（§4.9）。
		hash := chat.RequestHash(append([]string{"send", sessionID, body.Text, mode}, body.Attachments...)...)
		record, _, err := h.service.DoIdempotent(ctx, "send_message:"+sessionID,
			c.Request().Header.Get(idempotencyKeyHeader), hash,
			func(ctx context.Context, _ *repository.Idempotency) (repository.Idempotency, error) {
				var record repository.Idempotency
				started, err := h.service.StartWithAttachments(ctx, sessionID, body.Text, body.Attachments)
				if err != nil {
					return record, err
				}
				turnID := started.Turn.ID
				record.TurnID = &turnID
				record.Status = repository.IdempotencyDone
				return record, nil
			})
		if err != nil {
			return err
		}
		if record.TurnID == nil {
			return apperrKey(apperr.KindConflict, "api.error.turn_not_started", "ターンが開始されていません。", nil)
		}
		turn, err := h.service.APITurn(ctx, *record.TurnID)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusAccepted, startResponse{
			SessionID: sessionID,
			TurnID:    turn.ID,
			Seq:       turn.Seq,
			Status:    string(turn.Status),
			EventsURL: h.eventsURL(turn.ID),
		})
	case "followup":
		started, err := h.service.Followup(ctx, sessionID, body.Text, body.Attachments)
		if err != nil {
			return err
		}
		if started != nil && started.Turn != nil {
			return c.JSON(http.StatusAccepted, startResponse{
				SessionID: sessionID,
				TurnID:    started.Turn.ID,
				Seq:       started.Turn.Seq,
				Status:    string(started.Turn.Status),
				EventsURL: h.eventsURL(started.Turn.ID),
			})
		}
		followupID := ""
		if started != nil {
			followupID = started.FollowupID
		}
		return c.JSON(http.StatusAccepted, followupQueuedResponse{
			SessionID: sessionID, FollowupID: followupID, Status: "queued", EventsURL: nil,
		})
	case "inject":
		targetID, err := h.service.InjectWithID(ctx, sessionID, body.Text, body.Attachments, body.InjectID)
		if err != nil {
			return err
		}
		if targetID == "" {
			// 実行中ターンを特定できないと events_url が壊れるため返さない。
			return apperrKey(apperr.KindConflict, "api.error.turn_not_running", "実行中のターンがありません", chat.ErrTurnNotRunning)
		}
		return c.JSON(http.StatusAccepted, injectResponse{
			SessionID: sessionID, TurnID: targetID, Status: "injected", EventsURL: h.eventsURL(targetID),
		})
	default:
		return apperrKey(apperr.KindValidation, "api.error.invalid_mode", "modeが不正です。", nil)
	}
}

// UploadAttachments は POST /api/v1/sessions/{id}/attachments（§4.3）。
// 形式・上限は既存 Web UI 経路と同じ（attachments[] フィールド、BodyLimit ミドルウェア）。
func (h *API) UploadAttachments(c *echo.Context) error {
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
	rows, err := h.service.UploadAttachments(request.Context(), c.Param("id"), files)
	if err != nil {
		return err
	}
	uploaded := make([]attachmentJSON, 0, len(rows))
	for _, row := range rows {
		uploaded = append(uploaded, attachmentResponseOf(row))
	}
	return c.JSON(http.StatusCreated, attachmentsResponse{Attachments: uploaded})
}

// ShowTurn は GET /api/v1/turns/{id}（§4.3）。存在しなければ 404。
func (h *API) ShowTurn(c *echo.Context) error {
	turn, err := h.service.APITurn(c.Request().Context(), c.Param("id"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, turnDTOFrom(turn, ""))
}

// CancelTurn は POST /api/v1/turns/{id}/cancel（§4.8）。冪等。
func (h *API) CancelTurn(c *echo.Context) error {
	ctx := c.Request().Context()
	turnID := c.Param("id")
	if _, err := h.service.APITurn(ctx, turnID); err != nil {
		return err
	}
	if err := h.service.Stop(ctx, turnID); err != nil {
		// 終了済みターンへの cancel は 409 ではなく 200 で現ターン DTO を返す（冪等）。
		// まだ running のときだけエラーを返す（Stop が効かなければ競合として扱う）。
		turn, getErr := h.service.APITurn(ctx, turnID)
		if getErr != nil {
			return getErr
		}
		if turn.Status == repository.TurnRunning {
			return err
		}
		return c.JSON(http.StatusOK, turnDTOFrom(turn, ""))
	}
	turn, err := h.service.APITurn(ctx, turnID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, turnDTOFrom(turn, ""))
}

// TurnEvents は GET /api/v1/turns/{id}/events（§4.7）。
// Bearer 認証下で既存購読を流用し、予約トークンは消費しない。
// Last-Event-ID ヘッダまたは ?after=<event_seq> があればリングバッファから続きを replay し、
// 溢れて続きが無ければ meta+snapshot+status へ落ちる。id: 行は API 経路だけが出力する。
// 実行中は差分が流れ、終了済みは保持期間内なら replay、外なら終端イベント 1 件で閉じる。
// 切断は購読解除のみで生成は止まらない（既存挙動）。heartbeat は既存 SSE Writer の方式。
func (h *API) TurnEvents(c *echo.Context) error {
	ctx := c.Request().Context()
	turnID := c.Param("id")
	// 一時セッションのターンは公開 API から参照させない。
	if _, err := h.service.APITurn(ctx, turnID); err != nil {
		return err
	}
	after, err := parseAfterParam(c.Request().Header.Get("Last-Event-ID"), c.QueryParam("after"), h.service.Locale())
	if err != nil {
		return err
	}

	sub, err := h.service.SubscribeAfter(turnID, "", after)
	if err != nil {
		if errors.Is(err, chat.ErrTurnFinished) {
			event, terminalErr := h.service.Terminal(ctx, turnID)
			if terminalErr != nil {
				return terminalErr
			}
			writer := sse.NewWriter(c.Response())
			if writeErr := writer.EventWithID(event.ID(), event.Name, event.Payload); writeErr != nil {
				h.logger.Debug("SSE の終端イベント送信に失敗しました", "turn_id", turnID, "error", writeErr)
			}
			return nil
		}
		return err
	}
	defer sub.Cancel()

	writer := sse.NewWriter(c.Response())
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return nil
		}
		var writeErr error
		if event.Comment != "" {
			writeErr = writer.Comment(event.Comment)
		} else {
			writeErr = writer.EventWithID(event.ID(), event.Name, event.Payload)
		}
		if writeErr != nil {
			// クライアントの切断は購読解除として扱い、生成は継続させる。
			h.logger.Debug("SSE の送信を終了しました", "turn_id", turnID, "error", writeErr)
			return nil
		}
	}
}

// parseAfterParam は Last-Event-ID（ヘッダ優先）と ?after から replay 起点を返す。
// 非数値・負数は 422。どちらも無ければ -1（replay せず従来どおり購読）。
func parseAfterParam(lastEventID, query string, locales ...i18n.Locale) (int64, error) {
	raw := query
	if lastEventID != "" {
		raw = lastEventID
	}
	if raw == "" {
		return -1, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, apperrKey(apperr.KindValidation, "api.error.invalid_after", "afterが不正です。", nil)
	}
	return n, nil
}

// DeleteSession は DELETE /api/v1/sessions/{id}（セッションをゴミ箱へ移動）。
func (h *API) DeleteSession(c *echo.Context) error {
	if _, err := h.service.TrashSession(c.Request().Context(), c.Param("id")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// maintenanceResponse は GET /api/v1/maintenance の成功応答。
type maintenanceResponse struct {
	Stats      maintenanceStatsDTO `json:"stats"`
	Trash      []trashItemDTO      `json:"trash"`
	TrashTotal int                 `json:"trash_total"`
}

// maintenanceStatsDTO はゴミ箱統計の DTO。
type maintenanceStatsDTO struct {
	TrashedSessions    int   `json:"trashed_sessions"`
	DBFileBytes        int64 `json:"db_file_bytes"`
	MaxSessionsPerCWD  int   `json:"max_sessions_per_cwd"`
	TrashRetentionDays int   `json:"trash_retention_days"`
}

// trashItemDTO はゴミ箱一覧 1 件の DTO。
type trashItemDTO struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	DeletedAt    time.Time `json:"deleted_at"`
	AutoDeleteAt time.Time `json:"auto_delete_at"`
	CWD          string    `json:"cwd"`
}

// Maintenance は GET /api/v1/maintenance の統計とゴミ箱一覧を返す。
func (h *API) Maintenance(c *echo.Context) error {
	stats, err := h.service.MaintenanceStats(c.Request().Context())
	if err != nil {
		return err
	}
	trash, err := h.service.TrashedSessions(c.Request().Context(), 20, 0)
	if err != nil {
		return err
	}
	items := make([]trashItemDTO, 0, len(trash.Items))
	for _, it := range trash.Items {
		items = append(items, trashItemDTO{
			ID:           it.ID,
			Title:        it.Title,
			DeletedAt:    it.DeletedAt,
			AutoDeleteAt: it.AutoDeleteAt,
			CWD:          it.CWD,
		})
	}
	return c.JSON(http.StatusOK, maintenanceResponse{
		Stats: maintenanceStatsDTO{
			TrashedSessions:    stats.TrashedSessions,
			DBFileBytes:        stats.DBFileBytes,
			MaxSessionsPerCWD:  stats.Retention.MaxSessionsPerCWD,
			TrashRetentionDays: stats.Retention.TrashRetentionDays,
		},
		Trash:      items,
		TrashTotal: trash.Total,
	})
}

// maintenanceRunResponse は POST /api/v1/maintenance の成功応答。
type maintenanceRunResponse struct {
	Sessions  int   `json:"sessions"`
	Orphans   int   `json:"orphans"`
	FileBytes int64 `json:"file_bytes"`
	Warnings  int   `json:"warnings"`
}

// RunMaintenance は POST /api/v1/maintenance のゴミ箱片付けを実行する。
func (h *API) RunMaintenance(c *echo.Context) error {
	result, err := h.service.Maintenance(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, maintenanceRunResponse{
		Sessions:  result.Sessions,
		Orphans:   result.Orphans,
		FileBytes: result.FileBytes,
		Warnings:  len(result.Warnings),
	})
}

// 型が未使用にならないよう run を参照する（Event 型は Terminal 経由で使う）。
var _ run.Event
