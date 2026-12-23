package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/render"
	"freeman/web"
)

func TestErrorHandlerConvertsErrors(t *testing.T) {
	var logBuf bytes.Buffer
	e := echo.New()
	e.HTTPErrorHandler = testErrorHandler(t, slog.New(slog.NewTextHandler(&logBuf, nil))).Handle

	e.GET("/validation", func(c *echo.Context) error {
		return apperr.New(apperr.KindValidation, "入力が不正です", nil)
	})
	e.GET("/conflict", func(c *echo.Context) error {
		return apperr.New(apperr.KindConflict, "実行中です", nil)
	})
	e.GET("/not-found", func(c *echo.Context) error {
		return apperr.New(apperr.KindNotFound, "見つかりません", nil)
	})
	e.GET("/upstream", func(c *echo.Context) error {
		return apperr.New(apperr.KindUpstream, "上流が失敗しました", nil)
	})
	e.GET("/http-error", func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusBadRequest, "ホストヘッダが不正です。")
	})
	e.GET("/unknown", func(c *echo.Context) error {
		return errors.New("内部の秘密の詳細")
	})

	tests := []struct {
		path        string
		wantStatus  int
		wantMessage string
	}{
		{path: "/validation", wantStatus: http.StatusUnprocessableEntity, wantMessage: "入力が不正です"},
		{path: "/conflict", wantStatus: http.StatusConflict, wantMessage: "実行中です"},
		{path: "/not-found", wantStatus: http.StatusNotFound, wantMessage: "見つかりません"},
		{path: "/upstream", wantStatus: http.StatusBadGateway, wantMessage: "上流が失敗しました"},
		{path: "/http-error", wantStatus: http.StatusBadRequest, wantMessage: "ホストヘッダが不正です。"},
		{path: "/unknown", wantStatus: http.StatusInternalServerError, wantMessage: msgInternalError},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+tt.path, nil))

			if rec.Code != tt.wantStatus {
				t.Fatalf("ステータス = %d, want %d", rec.Code, tt.wantStatus)
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("エラー本文が JSON ではありません: %v: %s", err, rec.Body.String())
			}
			if body.Error != tt.wantMessage {
				t.Errorf("エラー本文 = %q, want %q", body.Error, tt.wantMessage)
			}
		})
	}

	if strings.Contains(recBodyFor(t, e, "/unknown"), "内部の秘密の詳細") {
		t.Error("内部エラーの詳細がレスポンスに漏れています")
	}
	if !strings.Contains(logBuf.String(), "内部の秘密の詳細") {
		t.Errorf("内部エラーがログに残っていません: %s", logBuf.String())
	}
}

// TestAPIErrCodeTurnNotRunning は文言ではなく sentinel で turn_not_running を判定することを固定する。
func TestAPIErrCodeTurnNotRunning(t *testing.T) {
	withSentinel := apperr.New(apperr.KindConflict, "実行中のターンがありません。", chat.ErrTurnNotRunning)
	if got := apiErrCode(withSentinel, http.StatusConflict, withSentinel.Message); got != "turn_not_running" {
		t.Errorf("sentinel 付き conflict = %q, want turn_not_running", got)
	}
	// 同じ文言でも sentinel が無ければ session_busy（文言判定へ戻っていないことの確認）。
	messageOnly := apperr.New(apperr.KindConflict, "実行中のターンがありません", nil)
	if got := apiErrCode(messageOnly, http.StatusConflict, messageOnly.Message); got != "session_busy" {
		t.Errorf("sentinel なし conflict = %q, want session_busy", got)
	}
}

// recBodyFor は path への GET の本文を返す。
func recBodyFor(t *testing.T, e *echo.Echo, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
	return rec.Body.String()
}

func TestErrorHandlerHeadHasNoBody(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = testErrorHandler(t, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))).Handle
	e.HEAD("/missing", func(c *echo.Context) error {
		return apperr.New(apperr.KindNotFound, "見つかりません", nil)
	})

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "http://localhost/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("ステータス = %d, want 404", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD の本文 = %q, want 空", rec.Body.String())
	}
}

// testErrorHandler は埋め込みテンプレートを解析した ErrorHandler を返す。
func testErrorHandler(t *testing.T, logger *slog.Logger) *ErrorHandler {
	t.Helper()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの解析に失敗しました: %v", err)
	}
	return NewErrorHandler(logger, renderer, markdown.New())
}

// TestErrorHandlerReturnsHTMLForBrowser は、ブラウザの画面遷移（フォーム送信・リンク）には
// HTML のエラーページを返し、JSON をそのまま見せないことを固定する。
func TestErrorHandlerReturnsHTMLForBrowser(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = testErrorHandler(t, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))).Handle
	e.POST("/sessions", func(c *echo.Context) error {
		return apperr.New(apperr.KindValidation, "モデルが設定されていません。", nil)
	})

	req := httptest.NewRequest(http.MethodPost, "http://localhost/sessions", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("ステータス = %d, want 422", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"モデルが設定されていません。", "Freeman", "HTTP 422", `href="/"`} {
		if !strings.Contains(body, want) {
			t.Errorf("エラーページに %q がありません: %s", want, body)
		}
	}
}

// TestErrorHandlerKeepsJSONForFetch は、fetch（Accept: application/json）には
// 従来どおり JSON を返すことを固定する。
func TestErrorHandlerKeepsJSONForFetch(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = testErrorHandler(t, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))).Handle
	e.POST("/turns/1/stop", func(c *echo.Context) error {
		return apperr.New(apperr.KindNotFound, "見つかりません", nil)
	})

	req := httptest.NewRequest(http.MethodPost, "http://localhost/turns/1/stop", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("エラー本文が JSON ではありません: %v: %s", err, rec.Body.String())
	}
	if body.Error != "見つかりません" {
		t.Errorf("エラー本文 = %q, want 見つかりません", body.Error)
	}
}
