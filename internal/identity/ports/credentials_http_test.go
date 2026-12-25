package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// The wire contract of the sign-in change refusals (the rules are proven in domain and app/command).
func TestCredentialRefusals_StatusAndCode(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{authority.ErrCredentialsStaffOnly, 403, "staff_authority_required"},
		{emailchange.ErrSelfDecision, 403, "self_modification_forbidden"},
		{authority.ErrAdminTierOnly, 403, "admin_tier_required"},
		{command.ErrCredentialsMemberInactive, 409, "user_inactive"},
		{command.ErrMemberAlreadyActive, 409, "user_already_active"},
		{command.ErrMemberNotLeft, 409, "user_not_left"},
		{command.ErrEmailTaken, 409, "email_taken"},
		{person.ErrSameEmail, 422, "email_same"},
		{command.ErrEmailChangePending, 409, "email_change_pending"},
		{emailchange.ErrNotFound, 404, "email_change_request_not_found"},
		{emailchange.ErrNotPending, 409, "email_change_request_not_pending"},
		{command.ErrUserNotFound, 404, "user_not_found"},
		{command.ErrPersonNotFound, 404, "person_not_found"},
	} {
		rec := httptest.NewRecorder()
		writeCredentialError(rec, log, r, fmt.Errorf("command: %w", c.err))
		var body struct {
			Error string `json:"error"`
		}
		if rec.Code != c.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error != c.code {
			t.Errorf("%v: answered %d %s, want %d %s", c.err, rec.Code, rec.Body, c.status, c.code)
		}
	}
}

func TestWriteTemporaryPassword_IsNeverCached(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	writeTemporaryPassword(w, slog.New(slog.NewTextHandler(io.Discard, nil)), r, "Temp-pass-1", nil)
	if w.Code != http.StatusCreated || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("got %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

func TestDrugLicenceRefusals_StatusAndCode(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{companylicence.ErrNotFound, 404, ErrCodeDrugLicenceNotFound},
		{companylicence.ErrDuplicate, 409, ErrCodeDrugLicenceDuplicate},
		{companylicence.ErrVersionConflict, 409, ErrCodeDrugLicenceVersionConflict},
		{companylicence.ErrLimit, 422, ErrCodeDrugLicenceLimit},
	} {
		rec := httptest.NewRecorder()
		writeDrugLicenceError(rec, log, r, fmt.Errorf("command: %w", c.err))
		var body ErrorResponse
		if rec.Code != c.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error != c.code {
			t.Errorf("%v: answered %d %s, want %d %s", c.err, rec.Code, rec.Body, c.status, c.code)
		}
	}
}
