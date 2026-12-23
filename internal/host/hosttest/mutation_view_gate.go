//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// writerWith creates a Sales Manager (it outranks executives and holds the
// directory views) that additionally holds granted and loses revoked by
// override, and logs it in.
func (f HTTPFixture) WriterWith(t *testing.T, owner RegisteredTenant, prefix string, granted, revoked []string) (CreatedMember, string) {
	t.Helper()
	m := f.CreateMember(t, owner, prefix)
	f.AssignRole(t, owner.AccessToken, m.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	f.GrantOverrides(t, owner.AccessToken, m.MembershipID, granted, revoked)
	return m, f.LoginToken(t, m.Email, m.Password)
}

func (f HTTPFixture) Want204(t *testing.T, label string, r HttpResp) {
	t.Helper()
	if r.Status != http.StatusNoContent || len(r.Body) != 0 {
		t.Errorf("%s: %d %q, want 204 with no body (the caller may write but not read)", label, r.Status, r.Body)
	}
}
