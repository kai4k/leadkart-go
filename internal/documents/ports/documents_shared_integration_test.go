//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package ports_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_ShareLinks_CreateOpenRevoke(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	link, revocations := f.SharedLink(t)

	open := f.Opened(t, link.Token, "198.51.100.1")
	f.WantStatus(t, "open", open, http.StatusOK)
	assert.Equal(t, "%PDF-1.7 sample", string(open.Body))
	assert.Equal(t, "application/pdf", open.Header.Get("Content-Type"))
	assert.Equal(t, "private, no-store", open.Header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", open.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", open.Header.Get("Referrer-Policy"))

	f.WantStatus(t, "revoke", f.DoWithHeaders(t, http.MethodPost, revocations, f.Owner.AccessToken,
		map[string]any{"reason": "sent to the wrong party"}, map[string]string{"X-Command-Id": uuid.NewString()}), http.StatusOK)

	revoked := f.Opened(t, link.Token, "198.51.100.2")
	f.WantStatus(t, "revoked", revoked, http.StatusNotFound)
	assert.Contains(t, string(revoked.Body), "shared_document_not_found")
	assert.Equal(t, "private, no-store", revoked.Header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", revoked.Header.Get("X-Content-Type-Options"))
	unknown := strings.Repeat("A", len(link.Token))
	for name, token := range map[string]string{
		"unknown": unknown, "malformed": "x", "trailing slash": unknown + "/", "more segments": unknown + "/more",
	} {
		r := f.Opened(t, token, "198.51.100.3")
		assert.Equal(t, http.StatusNotFound, r.Status, name)
		assert.Equal(t, string(revoked.Body), string(r.Body), name)
	}
}

func TestSharedDocument_RateLimitedPerClient(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPrintFixture(t)
	// A different token each time: the limit is the client's, whatever it asks for.
	for i := range 10 {
		f.WantStatus(t, "within the burst", f.Opened(t, strings.Repeat("A", 40+i), "198.51.100.7"), http.StatusNotFound)
	}
	limited := f.Opened(t, "B", "198.51.100.7")
	f.WantStatus(t, "over the burst", limited, http.StatusTooManyRequests)
	assert.NotEmpty(t, limited.Header.Get("Retry-After"))
	// the answer is about a URL that holds a secret: no cache keeps it
	assert.Equal(t, "no-store", limited.Header.Get("Cache-Control"))
	f.WantStatus(t, "another client", f.Opened(t, "B", "198.51.100.8"), http.StatusNotFound)
}

// syncBuffer is a log sink the server's goroutines can write while the test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The token opens the document to whoever holds it, so no log line and no span carries it.
func TestHTTP_ShareLinks_TokenStaysOutOfLogsAndSpans(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	spans := tracetest.NewSpanRecorder()
	f := hosttest.NewPrintFixtureObserved(t, slog.New(slog.NewJSONHandler(&logs, nil)),
		otelhttp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))))
	link, _ := f.SharedLink(t)

	f.WantStatus(t, "open", f.Opened(t, link.Token, "198.51.100.1"), http.StatusOK)
	f.WantStatus(t, "slash", f.Opened(t, link.Token+"/", "198.51.100.1"), http.StatusNotFound)

	f.Close()
	assert.NotContains(t, logs.String(), link.Token)
	assert.Contains(t, logs.String(), hosttest.SharedDocuments+"redacted", "the request is still logged")
	require.NotEmpty(t, spans.Ended())
	for _, span := range spans.Ended() {
		assert.NotContains(t, span.Name(), link.Token)
		for _, a := range span.Attributes() {
			assert.NotContains(t, a.Value.String(), link.Token, "%s of %s", a.Key, span.Name())
		}
	}
}
