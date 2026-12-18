package ports

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app"
)

// RG2-M6: the operator's companies list refuses what it cannot use, as every other list does: a
// page_size that is not a positive integer is 400 invalid_page_size (it was silently the default), and
// a cursor that decodes but carries no UUID id is 400 invalid_cursor (it was a 500 in the repository).
// An empty app.Application proves the request is refused before the query runs.
func TestListAllTenants_RefusesABadPageSizeAndATamperedCursor(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// sealed by the real sealer (Encode), so each reaches the shape check it names; a hand-made base64 cursor never gets that far
	at := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	mint := func(c pagination.Cursor) string {
		token, err := pagination.Encode(c, pagination.BindPlatform(pagination.ListIdentityTenants))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	tampered := mint(pagination.Cursor{SortValue: at, ID: "not-a-uuid"})
	sortOnly := mint(pagination.Cursor{SortValue: at})
	unsealed := base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"s":"2026-11-27T00:00:00Z","i":"0197f000-0000-7000-8000-000000000001"}`)) // well-formed, never sealed by this API
	for name, tc := range map[string]struct{ query, code string }{
		"page_size not a number": {"page_size=abc", ErrCodeInvalidPageSize},
		"page_size zero":         {"page_size=0", ErrCodeInvalidPageSize},
		"cursor id not a uuid":   {"cursor=" + tampered, ErrCodeInvalidCursor},
		"cursor without an id":   {"cursor=" + sortOnly, ErrCodeInvalidCursor},
		"cursor never sealed":    {"cursor=" + unsealed, ErrCodeInvalidCursor},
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
