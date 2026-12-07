package ports

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// Review T7: the switch's own refusals on the wire. Its 401 stale_token carries the Bearer
// challenge like authn's (the BFF refreshes only on 401 + WWW-Authenticate); a 422 never does.
func TestSwitchCompany_RefusalsOnTheWire(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		name      string
		err       error
		status    int
		code      string
		field     string
		challenge bool
	}{
		{"a session no longer current", command.ErrSessionNotCurrent, http.StatusUnauthorized, ErrCodeStaleToken, "", true},
		{"not yours", command.ErrCompanyNotYours, http.StatusUnprocessableEntity, ErrCodeValidationFailed, FieldCodeNotYours, false},
		{"already current", command.ErrAlreadyCurrent, http.StatusUnprocessableEntity, ErrCodeValidationFailed, FieldCodeAlreadyCurrent, false},
		{"a suspended company", command.ErrTenantSuspended, http.StatusForbidden, ErrCodeTenantSuspended, "", false},
		{"anything else", errors.New("db down"), http.StatusInternalServerError, ErrCodeInternalError, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/company-switches", nil)
			if !writeSwitchCompanyRefusal(rec, log, r, c.err) {
				t.Fatal("the refusal was not written")
			}
			var body struct {
				Error  string              `json:"error"`
				Errors map[string][]string `json:"errors"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s: %v", rec.Body.Bytes(), err)
			}
			if rec.Code != c.status || body.Error != c.code {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body.Bytes(), c.status, c.code)
			}
			if c.field != "" && (len(body.Errors["membership_id"]) != 1 || body.Errors["membership_id"][0] != c.field) {
				t.Fatalf("errors %v, want membership_id [%s]", body.Errors, c.field)
			}
			if got := rec.Header().Get("WWW-Authenticate"); (got == `Bearer realm="leadkart"`) != c.challenge || (!c.challenge && got != "") {
				t.Fatalf("WWW-Authenticate %q, want the Bearer challenge: %v", got, c.challenge)
			}
		})
	}
	if writeSwitchCompanyRefusal(httptest.NewRecorder(), log, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), nil) {
		t.Fatal("no error wrote a refusal")
	}
}
