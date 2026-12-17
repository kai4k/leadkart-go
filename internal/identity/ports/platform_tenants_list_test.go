package ports

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app"
)

// RG2-M6: the operator's companies list refuses what it cannot use, as every other list does: a
// page_size that is not a positive integer is 400 invalid_page_size (it was silently the default), and
// a cursor that decodes but carries no UUID id is 400 invalid_cursor (it was a 500 in the repository).
// An empty app.Application proves the request is refused before the query runs.
func TestListAllTenants_RefusesABadPageSizeAndATamperedCursor(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tampered := base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"s":"2026-11-27T00:00:00Z","i":"not-a-uuid"}`))
	sortOnly := base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"s":"2026-11-27T00:00:00Z"}`))
	for name, tc := range map[string]struct{ query, code string }{
		"page_size not a number": {"page_size=abc", ErrCodeInvalidPageSize},
		"page_size zero":         {"page_size=0", ErrCodeInvalidPageSize},
		"cursor id not a uuid":   {"cursor=" + tampered, ErrCodeInvalidCursor},
		"cursor without an id":   {"cursor=" + sortOnly, ErrCodeInvalidCursor},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?"+tc.query, http.NoBody)
			rec := httptest.NewRecorder()
			handleListAllTenants(log, app.Application{}).ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("%s: %d %s, want 400 %s", tc.query, rec.Code, rec.Body.String(), tc.code)
			}
		})
	}
}
