package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

func TestCorrelationIDFromContext_NoBinding_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	if got := httpmw.CorrelationIDFromContext(t.Context()); got != "" {
		t.Fatalf("ctx without binding: got %q want empty", got)
	}
}

// Review AUD M-9: a client's correlation id is kept only in its canonical 36-character form (a URN,
// braced or bare-hex spelling is replaced), and the context says whether the id came from the client
// (a hint, not attribution) or was minted here.
func TestCorrelation_KeepsOnlyACanonicalClientIDAndSaysSo(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for hdr, wantClient := range map[string]bool{
		id: true, "abc-not-a-uuid": false, strings.Repeat("A", 100): false, "   ": false, "urn:uuid:" + id: false, "{" + id + "}": false, strings.ReplaceAll(id, "-", ""): false, "": false,
	} {
		var observed string
		var client bool
		mw := httpmw.Correlation()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			observed, client = httpmw.CorrelationIDFromContext(r.Context()), httpmw.CorrelationIDFromClient(r.Context())
		}))
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Header.Set(httpmw.CorrelationIDHeader, hdr)
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		if got := rec.Header().Get(httpmw.CorrelationIDHeader); got != observed {
			t.Errorf("header %q: echoed %q, bound %q", hdr, got, observed)
		}
		if client != wantClient || (wantClient && observed != id) || (!wantClient && (observed == hdr || len(observed) != 36)) {
			t.Errorf("header %q: id %q client %v, want client %v", hdr, observed, client, wantClient)
		}
	}
}
