//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// addSecondOwner makes a new member of v's tenant a Company Owner and returns it.
func (f HTTPFixture) AddSecondOwner(t *testing.T, v RegisteredTenant, prefix string) CreatedMember {
	t.Helper()
	m := f.CreateMember(t, v, prefix)
	f.AssignRole(t, v.AccessToken, m.MembershipID, f.RoleIDByName(t, v.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	return m
}
