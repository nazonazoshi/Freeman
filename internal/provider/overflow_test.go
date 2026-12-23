package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/transcript"
)

func TestIsContextOverflowHTTP(t *testing.T) {
	client := &Client{}
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{
			name:   "http_413_payload_too_large",
			status: http.StatusRequestEntityTooLarge,
			body:   `{"error":{"message":"request entity too large"}}`,
			want:   true,
		},
		{
			name:   "code_context_length_exceeded",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"context_length_exceeded","message":"bad"}}`,
			want:   true,
		},
		{
			name:   "code_model_context_window_exceeded",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"model_context_window_exceeded","message":"exceeded"}}`,
			want:   true,
		},
		{
			name:   "message_maximum_context_length",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"This model's maximum context length is 128000 tokens."}}`,
			want:   true,
		},
		{
			name:   "message_prompt_is_too_long",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"prompt is too long: 210000 tokens > 200000 maximum"}}`,
			want:   true,
		},
		{
			name:   "message_too_many_tokens",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"Too many tokens in request"}}`,
			want:   true,
		},
		{
			name:   "message_input_exceeds_context",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"input exceeds model context limit"}}`,
			want:   true,
		},
		{
			name:   "plain_body_maximum_prompt_length",
			status: http.StatusBadRequest,
			body:   `maximum prompt length exceeded`,
			want:   true,
		},
		{
			name:   "status_401_ignored",
			status: http.StatusUnauthorized,
			body:   `{"error":{"code":"context_length_exceeded","message":"maximum context length"}}`,
			want:   false,
		},
		{
			name:   "status_403_ignored",
			status: http.StatusForbidden,
			body:   `{"error":{"message":"prompt is too long"}}`,
			want:   false,
		},
		{
			name:   "status_404_ignored",
			status: http.StatusNotFound,
			body:   `{"error":{"message":"context window exceeded"}}`,
			want:   false,
		},
		{
			name:   "status_429_ignored",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"message":"too many tokens per minute"}}`,
			want:   false,
		},
		{
			name:   "unrelated_400_schema_error",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"invalid_request_error","message":"messages[0].role is required"}}`,
			want:   false,
		},
		{
			name:   "error_string_form",
			status: http.StatusBadRequest,
			body:   `{"error":"prompt is too long for this model"}`,
			want:   true,
		},
		{
			name:   "error_numeric_code",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":4130,"message":"maximum context length exceeded"}}`,
			want:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := client.httpError(tc.status, []byte(tc.body))
			if got := errors.Is(err, ErrContextOverflow); got != tc.want {
				t.Errorf("errors.Is(err, ErrContextOverflow) = %v, want %v (msg=%q)", got, tc.want, err.Message)
			}
		})
	}
}

func TestIsContextOverflowStreamEvents(t *testing.T) {
	t.Run("chat_sse_overflow", func(t *testing.T) {
		parser := newSSEParser(nil, nil)
		_, err := parser.Push("data: {\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"too long\"}}\n\n")
		if !errors.Is(err, ErrContextOverflow) {
			t.Fatalf("got %v, want ErrContextOverflow", err)
		}
	})

	t.Run("chat_sse_unrelated", func(t *testing.T) {
		parser := newSSEParser(nil, nil)
		_, err := parser.Push("data: {\"error\":{\"code\":\"server_error\",\"message\":\"internal error\"}}\n\n")
		if err == nil {
			t.Fatal("expected error")
		}
		if errors.Is(err, ErrContextOverflow) {
			t.Fatalf("unexpected ErrContextOverflow: %v", err)
		}
	})

	t.Run("chat_sse_string_error_overflow", func(t *testing.T) {
		parser := newSSEParser(nil, nil)
		_, err := parser.Push("data: {\"error\":\"prompt is too long\"}\n\n")
		if !errors.Is(err, ErrContextOverflow) {
			t.Fatalf("got %v, want ErrContextOverflow", err)
		}
	})

	t.Run("chat_sse_numeric_code_overflow", func(t *testing.T) {
		parser := newSSEParser(nil, nil)
		_, err := parser.Push("data: {\"error\":{\"code\":4001,\"message\":\"maximum context length exceeded\"}}\n\n")
		if !errors.Is(err, ErrContextOverflow) {
			t.Fatalf("got %v, want ErrContextOverflow", err)
		}
	})

	t.Run("responses_failed_overflow", func(t *testing.T) {
		parser := newResponsesParser(nil, nil)
		_, err := parser.Push("data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"model_context_window_exceeded\",\"message\":\"exceeds the context window\"}}}\n\n")
		if !errors.Is(err, ErrContextOverflow) {
			t.Fatalf("got %v, want ErrContextOverflow", err)
		}
	})

	t.Run("responses_error_event_overflow", func(t *testing.T) {
		parser := newResponsesParser(nil, nil)
		_, err := parser.Push("data: {\"type\":\"error\",\"message\":\"prompt is too long\"}\n\n")
		if !errors.Is(err, ErrContextOverflow) {
			t.Fatalf("got %v, want ErrContextOverflow", err)
		}
	})

	t.Run("responses_error_event_unrelated", func(t *testing.T) {
		parser := newResponsesParser(nil, nil)
		_, err := parser.Push("data: {\"type\":\"error\",\"code\":\"invalid_request\",\"message\":\"bad param\"}\n\n")
		if err == nil {
			t.Fatal("expected error")
		}
		if errors.Is(err, ErrContextOverflow) {
			t.Fatalf("unexpected ErrContextOverflow: %v", err)
		}
	})
}

func TestStreamDoesNotRetryOnContextOverflow400(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"maximum context length is 128000 tokens"}}`))
	}))
	defer server.Close()

	client, err := NewClient("test", config.ProviderConfig{
		BaseURL:        server.URL,
		Protocol:       "openai-chat",
		UserAgent:      config.DefaultUserAgent,
		TimeoutSeconds: 5,
	}, Options{
		Retry: &RetryPolicy{
			RequestMaxRetries: 2,
			StreamMaxRetries:  1,
			BaseDelay:         time.Millisecond,
			MaxDelay:          time.Millisecond,
			IdleTimeout:       time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	events, err := client.Stream(context.Background(), Request{
		Model:    "gpt-test",
		Messages: []transcript.Message{{Role: transcript.RoleUser, Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	var gotErr error
	for ev := range events {
		if ev.Kind == EventError {
			gotErr = ev.Err
		}
	}
	if !errors.Is(gotErr, ErrContextOverflow) {
		t.Fatalf("gotErr = %v, want ErrContextOverflow", gotErr)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("HTTP attempts = %d, want 1（stream_options 除去の再送をしないこと）", got)
	}
}

func TestStreamResponsesFailedOverflowEndToEnd(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"model_context_window_exceeded\",\"message\":\"exceeds the context window\"}}}\n\n"))
	}))
	defer server.Close()

	client, err := NewClient("test", config.ProviderConfig{
		BaseURL:        server.URL,
		Protocol:       "openai-responses",
		UserAgent:      config.DefaultUserAgent,
		TimeoutSeconds: 5,
	}, Options{
		Retry: &RetryPolicy{
			RequestMaxRetries: 1,
			StreamMaxRetries:  1,
			BaseDelay:         time.Millisecond,
			MaxDelay:          time.Millisecond,
			IdleTimeout:       time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	events, err := client.Stream(context.Background(), Request{
		Model:    "gpt-test",
		Messages: []transcript.Message{{Role: transcript.RoleUser, Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	var gotErr error
	for ev := range events {
		if ev.Kind == EventError {
			gotErr = ev.Err
		}
	}
	if !errors.Is(gotErr, ErrContextOverflow) {
		t.Fatalf("gotErr = %v, want ErrContextOverflow through consumeStream", gotErr)
	}
}
