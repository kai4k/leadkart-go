package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// A refused address names the field the caller typed it in.
func TestInvalidEmail_NamesItsField(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, tc := range []struct{ path, body, field string }{
		{"/api/v1/users", `{"email":"a..b@x.com","password":"Member-Pass-2026!x","first_name":"A","last_name":"B"}`, "email"},
		{"/api/v1/email-change-requests", `{"new_email":".a@x.com","reason":"new address"}`, "new_email"},
	} {
		rec := azServe(t, azClaims(p.Users.Create, p.Meta.TenantAdmin), http.MethodPost, tc.path, tc.body)
		var er ports.ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
			t.Fatalf("%s: %v %s", tc.path, err, rec.Body)
		}
		if got := er.Errors[tc.field]; rec.Code != http.StatusBadRequest || er.Error != ports.ErrCodeInvalidEmail || len(got) != 1 || got[0] != ports.ErrCodeInvalidEmail {
			t.Errorf("%s: %d %s, want 400 invalid_email on %s", tc.path, rec.Code, rec.Body, tc.field)
		}
	}
}

// Required arrays are [] and never null for a caller who holds nothing yet.
func TestCapabilities_RequiredArraysAreNeverNull(t *testing.T) {
	t.Parallel()
	rec := azServeApp(t, capabilitiesApp(t), azClaims(), http.MethodGet, "/api/v1/auth/me/capabilities", "")
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("capabilities: %v %d %s", err, rec.Code, rec.Body)
	}
	for _, key := range []string{"permissions", "effective_permissions", "roles", "companies"} {
		if raw := string(m[key]); raw == "" || raw == "null" {
			t.Errorf("%q is %q, want an array", key, raw)
		}
	}
}
