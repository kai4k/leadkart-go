package ports

import (
	"encoding/base64"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"familyId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseFamilyIDPath(w, r)
			return string(id), ok
		}, "familyId"},
		{"sessionId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseSessionIDPath(w, r)
			return id, ok
		}, "sessionId"},
		{"requestId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parsePermissionRequestIDPath(w, r)
			return string(id), ok
		}, "requestId"},
		{"personId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parsePersonIDPath(w, r)
			return string(id), ok
		}, "personId"},
		{"tenantId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseTenantIDPath(w, r)
			return string(id), ok
		}, "tenantId"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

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
