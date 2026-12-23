//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// pendingRequestIn files a tenant.admin elevation request as a fresh member of
// tenant owner and returns the member's token, the request id, and the member's
// membership id.
func (f HTTPFixture) PendingRequestIn(t *testing.T, owner RegisteredTenant, prefix string) (memberToken, requestID, membershipID string) {
	t.Helper()
	m := f.CreateMember(t, owner, prefix)
	f.AssignRole(t, owner.AccessToken, m.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	membershipID, memberToken = m.MembershipID, f.LoginToken(t, m.Email, m.Password)
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", memberToken, ports.CreatePermissionRequestRequest{
		Permission: permission.IdentityPermissions.Users.View,
		Reason:     "needs admin access for the quarter",
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create permission request: %d %s", resp.Status, resp.Body)
	}
	var cr ports.CreatePermissionRequestResponse
	if err := json.Unmarshal(resp.Body, &cr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return memberToken, cr.RequestID, membershipID
}
