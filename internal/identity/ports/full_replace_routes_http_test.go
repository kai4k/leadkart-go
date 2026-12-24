package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Every full-replace route refuses a body with a field left out, before it reaches the app
// (the app here has no handlers, so getting that far would not answer 400).
func TestFullReplaceRoutes_AnOmittedFieldIsRefused(t *testing.T) {
	t.Parallel()
	tenant := "/api/v1/tenants/" + azTenant
	for _, tc := range []struct{ path, body, missing string }{
		{tenant + "/profile", `{"legal_name":"L"}`, "display_name"},
		{tenant + "/statutory", `{"gst_number":"29ABCPE1234F1Z5"}`, "pan_number"},
		{tenant + "/admin-contact", `{"address":{}}`, "phone"},
		{tenant + "/admin-contact", `{"phone":"+919876543210"}`, "address"},
		{tenant + "/display-preferences", `{"locale":"en-IN","time_zone":"Asia/Kolkata","date_format":"DD/MM/YYYY"}`, "currency"},
		{tenant + "/settings", `{}`, "password_policy"},
		{"/api/v1/users/" + azSelf + "/profile", `{"designation":"Owner","status_message":""}`, "department"},
		{"/api/v1/users/" + azOther + "/permission-overrides", `{"granted":[],"overrides_version":"v"}`, "revoked"},
	} {
		rec := azServe(t, azClaims(permission.IdentityPermissions.Meta.TenantAdmin), http.MethodPatch, tc.path, tc.body)
		var er ports.ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
			t.Fatalf("%s: %v %d %s", tc.path, err, rec.Code, rec.Body)
		}
		if rec.Code != http.StatusBadRequest || er.Error != ports.ErrCodeInvalidBody || len(er.Errors[tc.missing]) == 0 {
			t.Errorf("%s without %q: %d %s", tc.path, tc.missing, rec.Code, rec.Body)
		}
	}
}

// A role write that names nothing, or leaves out what it must carry, is a 400, never a silent default.
func TestRoleWrites_ABodyThatNamesNothingIsRefused(t *testing.T) {
	t.Parallel()
	role := "/api/v1/roles/" + azRole
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPatch, role, `{}`},
		{http.MethodPatch, role, `null`},
		{http.MethodPost, "/api/v1/roles", `{"name":"Rep"}`},
		{http.MethodPut, role + "/permissions", `{}`},
	} {
		rec := azServe(t, bodyImpersonating(permission.IdentityPermissions.Roles.Create, permission.IdentityPermissions.Roles.Update), tc.method, tc.path, tc.body)
		var er ports.ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil || rec.Code != http.StatusBadRequest || er.Error != ports.ErrCodeInvalidBody {
			t.Errorf("%s %s %s: %d %s, want 400 %s", tc.method, tc.path, tc.body, rec.Code, rec.Body, ports.ErrCodeInvalidBody)
		}
	}
}
