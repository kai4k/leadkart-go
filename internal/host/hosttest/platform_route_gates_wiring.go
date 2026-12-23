//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// assertVictimIntact proves the victim's person, membership and tenant are
// exactly as registered: the token still verifies (global suspend
// rotates the stamp), the email is unchanged and the tenant is active.
func (f HTTPFixture) AssertVictimIntact(t *testing.T, what string, v RegisteredTenant) {
	t.Helper()
	u := f.GetUser(t, v.AccessToken, v.MembershipID)
	if u.Email != v.Email || u.Status != "active" {
		t.Errorf("%s: victim user changed: email=%q status=%q", what, u.Email, u.Status)
	}
	if got := f.tenantStatus(t, v); got != victimTenantStatus {
		t.Errorf("%s: victim tenant status %q, want %q", what, got, victimTenantStatus)
	}
}

// victimTenantStatus is the status of a freshly registered tenant.
const victimTenantStatus = "active"

func (f HTTPFixture) tenantStatus(t *testing.T, v RegisteredTenant) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+v.TenantID, v.AccessToken, nil)
	var td ports.TenantDto
	if err := json.Unmarshal(r.Body, &td); err != nil || r.Status != http.StatusOK {
		t.Fatalf("read victim tenant: %d %s", r.Status, r.Body)
	}
	return td.Status
}

// assertPersonNamesUnchanged proves the victim person's names are what they
// were before the attempt (the platform profile-update route renames).
func (f HTTPFixture) AssertPersonNamesUnchanged(t *testing.T, what string, v RegisteredTenant, before ports.UserDto) {
	t.Helper()
	u := f.GetUser(t, v.AccessToken, v.MembershipID)
	if u.FirstName != before.FirstName || u.LastName != before.LastName {
		t.Errorf("%s: person names changed to %q %q, want %q %q", what, u.FirstName, u.LastName, before.FirstName, before.LastName)
	}
}
