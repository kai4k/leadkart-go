//go:build integration

// arch-test:no-timeout-needed — every call runs under the fixture's server and the adapter's own deadline
// arch-test:no-synctest — real sockets and a real database
package main

import (
	"bytes"
	"encoding/json"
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

	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
)

const sharedDocuments = "/api/v1/shared-documents/"

// sharedLink makes a link to one printed sample as the owner and answers it with its revocations path.
func (f printFixture) sharedLink(t *testing.T) (documentsports.CreatedShareLinkDto, string) {
	t.Helper()
	path := "/api/v1/documents/" + string(sampleSlug) + "/" + uuid.NewString() + "/share-links"
	r := f.doWithHeaders(t, http.MethodPost, path, f.owner.AccessToken, map[string]any{}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.wantStatus(t, "create", r, http.StatusCreated)
	var created documentsports.CreatedShareLinkDto
	require.NoError(t, json.Unmarshal(r.body, &created))
	return created, path + "/" + created.ID + "/revocations"
}

// opened is the public read, by a caller with no session, from the client address.
func (f printFixture) opened(t *testing.T, token, client string) httpResp {
	t.Helper()
	return f.doWithHeaders(t, http.MethodGet, sharedDocuments+token, "", nil, map[string]string{"X-Forwarded-For": client})
}

func TestE2E_ShareLinks_CreateOpenRevoke(t *testing.T) {
	t.Parallel()
	f := newPrintFixture(t)
	link, revocations := f.sharedLink(t)

	open := f.opened(t, link.Token, "198.51.100.1")
	f.wantStatus(t, "open", open, http.StatusOK)
	assert.Equal(t, "%PDF-1.7 sample", string(open.body))
	assert.Equal(t, "application/pdf", open.header.Get("Content-Type"))
	assert.Equal(t, "private, no-store", open.header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", open.header.Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", open.header.Get("Referrer-Policy"))

	f.wantStatus(t, "revoke", f.doWithHeaders(t, http.MethodPost, revocations, f.owner.AccessToken,
		map[string]any{"reason": "sent to the wrong party"}, map[string]string{"X-Command-Id": uuid.NewString()}), http.StatusOK)

	revoked := f.opened(t, link.Token, "198.51.100.2")
	f.wantStatus(t, "revoked", revoked, http.StatusNotFound)
	assert.Contains(t, string(revoked.body), "shared_document_not_found")
	assert.Equal(t, "private, no-store", revoked.header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", revoked.header.Get("X-Content-Type-Options"))
	unknown := strings.Repeat("A", len(link.Token))
	for name, token := range map[string]string{
		"unknown": unknown, "malformed": "x", "trailing slash": unknown + "/", "more segments": unknown + "/more",
	} {
		r := f.opened(t, token, "198.51.100.3")
		assert.Equal(t, http.StatusNotFound, r.status, name)
		assert.Equal(t, string(revoked.body), string(r.body), name)
	}
}

func TestSharedDocument_RateLimitedPerClient(t *testing.T) {
	t.Parallel()
	f := newPrintFixture(t)
	// A different token each time: the limit is the client's, whatever it asks for.
	for i := range 10 {
		f.wantStatus(t, "within the burst", f.opened(t, strings.Repeat("A", 40+i), "198.51.100.7"), http.StatusNotFound)
	}
	limited := f.opened(t, "B", "198.51.100.7")
	f.wantStatus(t, "over the burst", limited, http.StatusTooManyRequests)
	assert.NotEmpty(t, limited.header.Get("Retry-After"))
	// the answer is about a URL that holds a secret: no cache keeps it
	assert.Equal(t, "no-store", limited.header.Get("Cache-Control"))
	f.wantStatus(t, "another client", f.opened(t, "B", "198.51.100.8"), http.StatusNotFound)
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
func TestE2E_ShareLinks_TokenStaysOutOfLogsAndSpans(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	spans := tracetest.NewSpanRecorder()
	f := newPrintFixtureObserved(t, slog.New(slog.NewJSONHandler(&logs, nil)),
		otelhttp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))))
	link, _ := f.sharedLink(t)

	f.wantStatus(t, "open", f.opened(t, link.Token, "198.51.100.1"), http.StatusOK)
	f.wantStatus(t, "slash", f.opened(t, link.Token+"/", "198.51.100.1"), http.StatusNotFound)

	f.Close()
	assert.NotContains(t, logs.String(), link.Token)
	assert.Contains(t, logs.String(), sharedDocuments+"redacted", "the request is still logged")
	require.NotEmpty(t, spans.Ended())
	for _, span := range spans.Ended() {
		assert.NotContains(t, span.Name(), link.Token)
		for _, a := range span.Attributes() {
			assert.NotContains(t, a.Value.String(), link.Token, "%s of %s", a.Key, span.Name())
		}
	}
}
