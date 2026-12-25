package ports

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
		{"domain not found", tenant.ErrNotFound, http.StatusNotFound, ErrCodeTenantNotFound},
		{"version conflict", tenant.VersionConflictError{Current: 7}, http.StatusConflict, ErrCodeTenantVersionConflict},
		{"invalid tenant", tenant.ErrInvalid, http.StatusUnprocessableEntity, ErrCodeTenantInvalid},
		{"invalid gstin", gst.ErrInvalid, http.StatusUnprocessableEntity, ErrCodeValidationFailed},
		{"invalid pan", pan.ErrInvalid, http.StatusUnprocessableEntity, ErrCodeValidationFailed},
		{"invalid phone", phone.ErrInvalid, http.StatusUnprocessableEntity, ErrCodeValidationFailed},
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
			var body ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Error != tc.wantCode {
				t.Errorf("code = %q, want %q", body.Error, tc.wantCode)
			}
			// C5-1: the conflict carries the version to reload at.
			if tc.wantCode == ErrCodeTenantVersionConflict && (body.CurrentVersion == nil || *body.CurrentVersion != 7) {
				t.Errorf("current_version = %v, want 7", body.CurrentVersion)
			}
		})
	}
}

// A refused name answers 422 under the aggregate's code with the request's field name, so the form can mark it.
func TestWriteRegisterInvalid_NamesTheRequestField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err         error
		code, field string
	}{
		{fmt.Errorf("%w: %w", tenant.ErrInvalid, humantext.Check("display_name", "a\u202eb")), ErrCodeTenantInvalid, "display_name"},
		{fmt.Errorf("%w: %w", person.ErrInvalid, humantext.Check("first_name", "a\u202eb")), ErrCodePersonInvalid, "admin_first_name"},
	} {
		if !registerFieldRefusal(tc.err) {
			t.Fatalf("%s is not treated as a field refusal", tc.field)
		}
		rec := httptest.NewRecorder()
		writeRegisterInvalid(rec, tc.err)
		var body struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := body.Errors[tc.field]; rec.Code != http.StatusUnprocessableEntity || body.Error != tc.code || len(got) != 1 || got[0] != "invalid_characters" {
			t.Errorf("%s: %d %s, want 422 %s errors{%s:[invalid_characters]}", tc.field, rec.Code, rec.Body, tc.code, tc.field)
		}
	}
}
