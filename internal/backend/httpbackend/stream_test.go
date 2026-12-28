package httpbackend

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

func TestSilentProviderTimesOut(t *testing.T) {
	for _, sendFirst := range []bool{false, true} {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if sendFirst {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
				w.(http.Flusher).Flush()
			}
			<-release
		}))
		c := New()
		c.streamIdle = 100 * time.Millisecond
		err := c.Stream(context.Background(), config.AccountConfig{BaseURL: srv.URL}, "", backend.ChatRequest{},
			func(backend.StreamChunk) error { return nil })
		close(release)
		srv.Close()
		be, ok := backend.AsBackendError(err)
		if !ok || be.Kind != backend.ErrKindTransient || !errors.Is(err, errStalled) || errors.Is(err, context.Canceled) {
			t.Errorf("sendFirst=%v: got %v", sendFirst, err)
		}
	}
}

func TestStreamEndings(t *testing.T) {
	const delta = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
	const textDelta = "event: content_block_delta\ndata: {\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
	for name, tc := range map[string]struct {
		auth, body string
		want       backend.ErrorKind // "" means success
	}{
		"openai done":            {config.AuthBearer, delta + "data: [DONE]\n\n", ""},
		"openai finish only":     {config.AuthBearer, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", ""},
		"openai cut off":         {config.AuthBearer, delta, backend.ErrKindTransient},
		"openai empty":           {config.AuthBearer, "", backend.ErrKindTransient},
		"openai error event":     {config.AuthBearer, delta + "data: {\"error\":{\"message\":\"slow down\",\"code\":429}}\n\n", backend.ErrKindRateLimit},
		"anthropic stop":         {config.AuthAnthropic, textDelta + "event: message_stop\ndata: {}\n\n", ""},
		"anthropic cut off":      {config.AuthAnthropic, textDelta, backend.ErrKindTransient},
		"anthropic overloaded":   {config.AuthAnthropic, "event: error\ndata: {\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n", backend.ErrKindTransient},
		"anthropic rate limited": {config.AuthAnthropic, "event: error\ndata: {\"error\":{\"type\":\"rate_limit_error\",\"message\":\"busy\"}}\n\n", backend.ErrKindRateLimit},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, tc.body)
		}))
		err := New().Stream(context.Background(), config.AccountConfig{BaseURL: srv.URL, AuthStyle: tc.auth}, "", backend.ChatRequest{},
			func(backend.StreamChunk) error { return nil })
		srv.Close()
		var got backend.ErrorKind
		if be, ok := backend.AsBackendError(err); ok {
			got = be.Kind
		}
		if got != tc.want || (tc.want == "") != (err == nil) {
			t.Errorf("%s: got %v, want kind %q", name, err, tc.want)
		}
	}
}

func TestStreamAnthropicResetsEventNameOnBlankLine(t *testing.T) {
	// After the blank line ending content_block_delta, a data-only line must
	// not inherit eventName="content_block_delta" and emit duplicate text.
	const body = "event: content_block_delta\n" +
		"data: {\"delta\":{\"type\":\"text_delta\",\"text\":\"first\"}}\n" +
		"\n" +
		"data: {\"delta\":{\"type\":\"text_delta\",\"text\":\"stale\"}}\n" +
		"\n" +
		"event: message_stop\n" +
		"data: {}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	var got string
	err := New().Stream(context.Background(), config.AccountConfig{BaseURL: srv.URL, AuthStyle: config.AuthAnthropic}, "", backend.ChatRequest{},
		func(ch backend.StreamChunk) error {
			got += ch.Delta
			return nil
		})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	if got != "first" {
		t.Fatalf("got %q, want %q (blank line did not reset SSE event name)", got, "first")
	}
}
