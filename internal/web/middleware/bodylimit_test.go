package middleware

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
)

func TestBodyLimit(t *testing.T) {
	const maxBytes = 8

	// 本文を読み切れるかを応答へ反映し、後続ハンドラの実行有無も記録する。
	ran := make([]bool, 0, 4)
	newHandler := func() *echo.Echo {
		ran = ran[:0]
		e := newEcho()
		e.POST("/sessions/:id/attachments", func(c *echo.Context) error {
			ran = append(ran, true)
			body, err := io.ReadAll(c.Request().Body)
			var tooLarge *http.MaxBytesError
			switch {
			case errors.As(err, &tooLarge):
				return c.String(http.StatusRequestEntityTooLarge, "too large")
			case err != nil:
				return c.String(http.StatusBadRequest, err.Error())
			}
			return c.String(http.StatusOK, string(body))
		})
		e.POST("/sessions/:id/turns", func(c *echo.Context) error {
			ran = append(ran, true)
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return c.String(http.StatusBadRequest, err.Error())
			}
			return c.String(http.StatusOK, string(body))
		})
		return e
	}
	limit := BodyLimit(BodyLimitConfig{MaxBytes: maxBytes, PathSuffixes: []string{"/attachments"}})
	unlimited := BodyLimit(BodyLimitConfig{PathSuffixes: []string{"/attachments"}})

	tests := []struct {
		name       string
		path       string
		body       string
		middleware func(*echo.Echo)
		wantStatus int
		wantBody   string
	}{
		{
			name:       "境界内はそのまま読める",
			path:       "/sessions/s1/attachments",
			body:       strings.Repeat("a", maxBytes),
			middleware: func(e *echo.Echo) { e.Pre(limit) },
			wantStatus: http.StatusOK,
			wantBody:   strings.Repeat("a", maxBytes),
		},
		{
			name:       "1 バイト超過は MaxBytesError",
			path:       "/sessions/s1/attachments",
			body:       strings.Repeat("a", maxBytes+1),
			middleware: func(e *echo.Echo) { e.Pre(limit) },
			wantStatus: http.StatusRequestEntityTooLarge,
			wantBody:   "too large",
		},
		{
			name:       "対象外のパスは上限を適用しない",
			path:       "/sessions/s1/turns",
			body:       strings.Repeat("a", maxBytes+1),
			middleware: func(e *echo.Echo) { e.Pre(limit) },
			wantStatus: http.StatusOK,
			wantBody:   strings.Repeat("a", maxBytes+1),
		},
		{
			name:       "MaxBytes が 0 なら上限なし",
			path:       "/sessions/s1/attachments",
			body:       strings.Repeat("a", maxBytes+1),
			middleware: func(e *echo.Echo) { e.Pre(unlimited) },
			wantStatus: http.StatusOK,
			wantBody:   strings.Repeat("a", maxBytes+1),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e := newHandler()
			test.middleware(e)
			request := httptest.NewRequest(http.MethodPost, "http://localhost"+test.path,
				strings.NewReader(test.body))
			rec := do(e, request)
			if rec.Code != test.wantStatus {
				t.Errorf("ステータス = %d, want %d: %s", rec.Code, test.wantStatus, rec.Body.String())
			}
			if got := rec.Body.String(); got != test.wantBody {
				t.Errorf("本文 = %q, want %q", got, test.wantBody)
			}
			// BodyLimit は打ち切るだけで後続ハンドラを止めない（超過の判定はハンドラ側）。
			if len(ran) != 1 {
				t.Errorf("後続ハンドラの実行回数 = %d, want 1", len(ran))
			}
		})
	}
}
