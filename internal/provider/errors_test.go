package provider

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestBackoff は指数バックオフが上限で頭打ちになることを確認する（R-PRV-3）。
func TestBackoff(t *testing.T) {
	policy := RetryPolicy{BaseDelay: 100 * time.Millisecond, MaxDelay: time.Second}
	tests := []struct {
		retry      int
		retryAfter time.Duration
		want       time.Duration
	}{
		{retry: 1, want: 100 * time.Millisecond},
		{retry: 2, want: 200 * time.Millisecond},
		{retry: 4, want: 800 * time.Millisecond},
		{retry: 5, want: time.Second},
		{retry: 30, want: time.Second},
		{retry: 1, retryAfter: 200 * time.Millisecond, want: 200 * time.Millisecond},
		{retry: 1, retryAfter: 10 * time.Second, want: time.Second},
	}
	for _, test := range tests {
		if got := backoff(policy, test.retry, test.retryAfter); got != test.want {
			t.Errorf("backoff(retry=%d, after=%s) = %s, want %s",
				test.retry, test.retryAfter, got, test.want)
		}
	}
}

// TestParseRetryAfter は秒数と HTTP 日時の両方を受け付ける。
func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter("3"); got != 3*time.Second {
		t.Errorf("parseRetryAfter(3) = %s", got)
	}
	if got := parseRetryAfter("0"); got != 0 {
		t.Errorf("parseRetryAfter(0) = %s, want 0", got)
	}
	if got := parseRetryAfter("not a date"); got != 0 {
		t.Errorf("不正値 = %s, want 0", got)
	}
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(past); got != 0 {
		t.Errorf("過去の日時 = %s, want 0", got)
	}
	future := time.Now().Add(2 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(future); got <= 0 || got > 3*time.Second {
		t.Errorf("未来の日時 = %s, want 0 < d <= 3s", got)
	}
}

// TestSanitizeMasksSecrets は API キー・認証ヘッダ・画像 data URL を伏せる（R-TRC-2）。
func TestSanitizeMasksSecrets(t *testing.T) {
	client := &Client{apiKey: "oc_sk_abcdef"}
	input := `{"api_key":"oc_sk_abcdef","Authorization":"Bearer oc_sk_abcdef",` +
		`"image":"data:image/png;base64,QUJDREVGRw=="}`
	got := client.sanitize(input)
	for _, secret := range []string{"oc_sk_abcdef", "QUJDREVGRw=="} {
		if strings.Contains(got, secret) {
			t.Errorf("伏せ字になっていません: %s", got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("伏せ字がありません: %s", got)
	}

	long := strings.Repeat("a", maxDiagnosticLength+100)
	if got := client.sanitize(long); len(got) > maxDiagnosticLength {
		t.Errorf("長さ = %d, want %d 以下", len(got), maxDiagnosticLength)
	}
}

// TestRetryableStatus は 429/5xx だけを再試行対象にする。
func TestRetryableStatus(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503, 504} {
		if !retryableStatus(status) {
			t.Errorf("status %d は再試行対象のはずです", status)
		}
	}
	for _, status := range []int{400, 401, 403, 404, 422} {
		if retryableStatus(status) {
			t.Errorf("status %d は再試行対象外のはずです", status)
		}
	}
}
