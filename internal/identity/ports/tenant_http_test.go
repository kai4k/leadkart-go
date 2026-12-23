package ports

import (
	"encoding/json"
	"errors"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The company names its gaps the way every record does (preflight M3): each field with what it blocks.
func TestTenantDto_NamesItsGaps(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(projectViewToDto(query.TenantView{MissingFields: []string{"gstin", "phone"}}))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{
		map[string]any{"field": "gstin", "blocks": []any{"quoting", "invoicing", "purchasing"}},
		map[string]any{"field": "phone", "blocks": []any{}},
	}, got["missing_fields"])

	raw, err = json.Marshal(projectViewToDto(query.TenantView{}))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"missing_fields":[],"incomplete":false`)
}

func TestWriteTenantMutationResult_MapsOutcomes(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name     string
		err      error
		status   int
		wantCode string
	}{
		{"not found", command.ErrTenantNotFound, http.StatusNotFound, ErrCodeTenantNotFound},
		{"platform tenant", command.ErrPlatformTenantUndeletable, http.StatusUnprocessableEntity, ErrCodePlatformTenantUndeletable},
		{"unexpected", errors.New("boom"), http.StatusInternalServerError, ErrCodeInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeTenantMutationError(rec, log, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/x", nil), tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.wantCode == "" {
				return
			}
			var body ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Error != tc.wantCode {
				t.Errorf("code = %q, want %q", body.Error, tc.wantCode)
			}
		})
	}
}
