//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// requestState reads one request's state as the owner sees it.
func (w *AttackWorld) RequestState(t *testing.T, id string) string {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, w.Owner.AccessToken, nil)
	var d ports.PermissionRequestDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
		t.Fatalf("read request %s: %d %s", id, r.Status, r.Body)
	}
	return d.State
}

// resetGrants puts a persona's overrides back to the route permissions only.
func (w *AttackWorld) ResetGrants(t *testing.T, key string, extra ...string) {
	t.Helper()
	w.F.GrantOverrides(t, w.Owner.AccessToken, w.Mid(t, key), append(AtkRoutePerms(), extra...), nil)
}

// denyIfPending closes a request a race left pending.
func (w *AttackWorld) DenyIfPending(t *testing.T, id string) {
	t.Helper()
	if w.RequestState(t, id) == "pending" {
		if r := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+id+"/deny", w.Tok(t, "admin"), ports.DenyPermissionRequestRequest{DecisionReason: "round over"}); r.Status != http.StatusOK {
			t.Fatalf("deny leftover: %d %s", r.Status, r.Body)
		}
	}
}

// listUsersAs lists a tenant's members as a scoped platform operator.
func (w *AttackWorld) ListUsersAs(t *testing.T, opTok, tenantID string) []ports.UserDto {
	t.Helper()
	r := w.F.DoWithHeaders(t, http.MethodGet, "/api/v1/users?page_size=200", opTok, nil, ScopeHdr(tenantID))
	var out ports.ListUsersResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("operator lists users of %s: %d %s", tenantID, r.Status, r.Body)
	}
	return out.Users
}
