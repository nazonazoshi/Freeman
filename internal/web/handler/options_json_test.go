package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
)

func TestDecodeOptionsBody(t *testing.T) {
	e := echo.New()

	t.Run("正常JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/options/prompt", strings.NewReader(`{"system_prompt_append":"hello"}`))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		c := e.NewContext(req, httptest.NewRecorder())

		var body struct {
			SystemPromptAppend string `json:"system_prompt_append"`
		}
		if err := decodeOptionsBody(c, &body); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if body.SystemPromptAppend != "hello" {
			t.Fatalf("got %q, want hello", body.SystemPromptAppend)
		}
	})

	t.Run("空本文は許容", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/options/config", nil)
		c := e.NewContext(req, httptest.NewRecorder())

		var body struct{}
		if err := decodeOptionsBody(c, &body); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("不正JSONは422", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/options/prompt", strings.NewReader("{bad"))
		c := e.NewContext(req, httptest.NewRecorder())

		var body struct{}
		err := decodeOptionsBody(c, &body)
		appErr, ok := errors.AsType[*apperr.Error](err)
		if !ok || appErr.Kind != apperr.KindValidation || appErr.Message != msgInvalidOptionsBody {
			t.Fatalf("got err=%v, want validation %q", err, msgInvalidOptionsBody)
		}
	})

	t.Run("サイズ超過は413", func(t *testing.T) {
		oversized := strings.Repeat("a", apiBodyLimit+1)
		req := httptest.NewRequest(http.MethodPost, "/options/prompt", strings.NewReader(oversized))
		c := e.NewContext(req, httptest.NewRecorder())

		var body struct{}
		err := decodeOptionsBody(c, &body)
		httpErr, ok := errors.AsType[*echo.HTTPError](err)
		if !ok || httpErr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("got err=%v, want 413", err)
		}
	})
}
