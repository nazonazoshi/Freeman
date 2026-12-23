package apperr_test

import (
	"errors"
	"net/http"
	"testing"

	"freeman/internal/apperr"
)

// TestKindStatus は種別と HTTP ステータスの対応を固定する。
func TestKindStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		kind apperr.Kind
		want int
	}{
		{kind: apperr.KindValidation, want: http.StatusUnprocessableEntity},
		{kind: apperr.KindNotFound, want: http.StatusNotFound},
		{kind: apperr.KindConflict, want: http.StatusConflict},
		{kind: apperr.KindForbidden, want: http.StatusForbidden},
		{kind: apperr.KindRunLimit, want: http.StatusTooManyRequests},
		{kind: apperr.KindUpstream, want: http.StatusBadGateway},
		// 未知の種別は 500 に落とす（ハンドラが種別を増やし忘れても 4xx にしない）。
		{kind: apperr.Kind(0), want: http.StatusInternalServerError},
		{kind: apperr.Kind(99), want: http.StatusInternalServerError},
	}
	for _, test := range tests {
		if got := test.kind.Status(); got != test.want {
			t.Errorf("Kind(%d).Status() = %d, want %d", test.kind, got, test.want)
		}
	}
}

// TestErrorCarriesMessageAndCause は本文と内部要因の持ち方を固定する。
func TestErrorCarriesMessageAndCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("接続に失敗しました")
	err := apperr.New(apperr.KindUpstream, "モデルを呼べません", cause)

	if err.Kind != apperr.KindUpstream {
		t.Fatalf("Kind = %d, want %d", err.Kind, apperr.KindUpstream)
	}
	if err.Message != "モデルを呼べません" {
		t.Fatalf("Message = %q", err.Message)
	}
	if got, want := err.Error(), "モデルを呼べません: 接続に失敗しました"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("errors.Is で内部要因を辿れません")
	}
	// echo.HTTPStatusCoder として種別のステータスを返す。
	if got := err.StatusCode(); got != http.StatusBadGateway {
		t.Fatalf("StatusCode() = %d, want %d", got, http.StatusBadGateway)
	}
}

// TestErrorWithoutCause は内部要因なしのとき本文だけを返すことを固定する。
func TestErrorWithoutCause(t *testing.T) {
	t.Parallel()
	err := apperr.New(apperr.KindNotFound, "セッションがありません", nil)

	if got, want := err.Error(), "セッションがありません"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if err.Unwrap() != nil {
		t.Fatalf("Unwrap = %v, want nil", err.Unwrap())
	}
	if got := err.StatusCode(); got != http.StatusNotFound {
		t.Fatalf("StatusCode() = %d, want %d", got, http.StatusNotFound)
	}
}
