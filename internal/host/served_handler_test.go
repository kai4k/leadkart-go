package host_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/host"
)

// A share token travels in its path: nothing the listener wraps, the tracer included, may read it.
func TestServedHandler_HidesTheShareTokenFromTheTracedChain(t *testing.T) {
	t.Parallel()
	var seen, secret string
	served := host.ServedHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen, secret = r.URL.Path+" "+r.RequestURI, httpmw.PathSecret(r, "shareTokenId")
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, documentsports.SharedDocumentsPath+"tok-123", nil)
	served.ServeHTTP(httptest.NewRecorder(), req)

	if strings.Contains(seen, "tok-123") || secret != "tok-123" {
		t.Fatalf("wrapped handler saw %q, secret %q", seen, secret)
	}
}
