//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// openImpersonation opens a session for the operator against tenant and returns
// the operator's token, the session's scoped token and the session id.
func (f HTTPFixture) OpenImpersonation(t *testing.T, tenantID string) (operatorTok string, out ports.CreateImpersonationSessionResponse) {
	t.Helper()
	p := permission.IdentityPermissions
	operatorTok = MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operatorTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantID, Reason: "ticket 4711 reach http session", DurationMinutes: 30})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.Status, resp.Body)
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return operatorTok, out
}

func (f HTTPFixture) RequireImpersonationRefused(t *testing.T, what, method, path, token string, body any) {
	t.Helper()
	r := f.AuthedJSON(t, method, path, token, body)
	if r.Status != http.StatusForbidden || ErrCodeOf(r) != "impersonation_not_allowed" {
		t.Errorf("%s: %s %s answered %d %s; want 403 impersonation_not_allowed", what, method, path, r.Status, r.Body)
	}
}
