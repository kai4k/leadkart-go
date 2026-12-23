//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// staffReactivate reactivates a member through a LeadKart operator's scope on the company (an
// owner's reactivation is staff's) and answers the fresh temporary password.
func (f HTTPFixture) StaffReactivate(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	r := f.staffReactivation(t, tenantID, membershipID)
	f.WantStatus(t, "staff reactivate "+membershipID, r, http.StatusCreated)
	return DecodeInto[ports.ReactivateUserResponse](t, r.Body).TemporaryPassword
}

// staffReactivation is staffReactivate's request, answered as it is.
func (f HTTPFixture) staffReactivation(t *testing.T, tenantID, membershipID string) HttpResp {
	t.Helper()
	return f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+membershipID+"/reactivate", f.StaffOperator(t), nil, ScopeHdr(tenantID))
}

// staffOperator mints a LeadKart operator who may reactivate any member of a company in scope, an
// owner included. Each is a fresh acting person, so a test of many rounds never spends one budget.
func (f HTTPFixture) StaffOperator(t *testing.T) string {
	t.Helper()
	p := permission.IdentityPermissions
	return MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.TenantsOwnership}, false)
}

// signInAfterReactivation signs a reactivated member in with the temporary password they were
// given (must-change cleared, as loginToken does), past the stamp the reactivation rotated.
func (f HTTPFixture) SignInAfterReactivation(t *testing.T, personID, addr, temp string) string {
	t.Helper()
	f.EvictStamp(t, personID)
	return f.LoginToken(t, addr, temp)
}
