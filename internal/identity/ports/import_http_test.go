package ports

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
)

func TestImportUsersHTTP_MapsAnswers(t *testing.T) {
	t.Parallel()
	refused := &bulkimport.RefusedError{Results: []bulkimport.RowResult{
		{Index: 0, OK: true},
		{Index: 1, Errors: map[string][]string{"email": {"already_member"}}},
	}}
	cases := []struct {
		name       string
		err        error
		status     int
		code       string
		retryAfter string
		results    int
	}{
		{"refused chunk", fmt.Errorf("wrapped: %w", refused), http.StatusUnprocessableEntity, bulkimport.ErrCodeChunkRefused, "", 2},
		{"company changed", fmt.Errorf("import: %w", bulkimport.ErrConflict), http.StatusConflict, bulkimport.ErrCodeConflict, "", 0},
		{"commit without X-Command-Id", fmt.Errorf("import: %w", bulkimport.ErrCommandIDRequired), http.StatusBadRequest, bulkimport.ErrCodeCommandIDRequired, "", 0},
		{"budget spent", &bulkimporthttp.RateLimitedError{RetryAfter: 1500 * time.Millisecond}, http.StatusTooManyRequests, bulkimport.ErrCodeRateLimited, "2", 0},
		{"below admin tier", authority.ErrAdminTierOnly, http.StatusForbidden, ErrCodeAdminTierRequired, "", 0},
		{"no authority", authority.ErrNoAuthority, http.StatusForbidden, ErrCodeForbidden, "", 0},
		{"unknown", errors.New("boom"), http.StatusInternalServerError, ErrCodeInternalError, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", nil)
			writeImportError(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			var body struct {
				Error   string                 `json:"error"`
				Results []bulkimport.RowResult `json:"results"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error != tc.code {
				t.Errorf("code = %q, want %q", body.Error, tc.code)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After = %q, want %q", got, tc.retryAfter)
			}
			if len(body.Results) != tc.results {
				t.Errorf("results = %d, want %d", len(body.Results), tc.results)
			}
		})
	}
}
