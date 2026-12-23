//go:build integration

package hosttest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// seededRole is a role added the way an operator repair would: through the repositories,
// without the policy (a super-admin role and a platform permission have no HTTP grant).
type SeededRole struct {
	Name       string
	Level      int
	SuperAdmin bool
	Perms      []string
}

// addSeededRoleMember adds a member of owner's company holding a new seeded role.
func (f HTTPFixture) AddSeededRoleMember(t *testing.T, owner RegisteredTenant, prefix string, sr SeededRole) CreatedMember {
	t.Helper()
	m := f.CreateMember(t, owner, prefix)
	tx := pg.NewTransactor(f.Pool)
	perms := make([]*permission.Permission, 0, len(sr.Perms))
	for _, p := range sr.Perms {
		perms = append(perms, permission.FromConstant(p))
	}
	r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tenancy.ID(owner.TenantID), sr.Name, false, sr.Level, sr.SuperAdmin, perms, time.Now())
	if err != nil {
		t.Fatalf("role %s: %v", sr.Name, err)
	}
	if err := adapters.NewRoleRepository(f.Pool, tx).Add(t.Context(), r); err != nil {
		t.Fatalf("add role %s: %v", sr.Name, err)
	}
	if err := adapters.NewMembershipRepository(f.Pool, tx).UpdateByID(t.Context(), tenancy.ID(owner.TenantID), memberid.ID(m.MembershipID),
		func(mm *membership.Membership) (bool, error) { return true, mm.AssignRole(r.ID(), time.Now()) }); err != nil {
		t.Fatalf("assign role %s: %v", sr.Name, err)
	}
	return m
}

// mintMemberToken issues a platform-tenant token for m carrying exactly perms
// (the member keeps its real, role-less membership).
func (f HTTPFixture) MintMemberToken(t *testing.T, plat RegisteredTenant, m CreatedMember, perms ...string) string {
	t.Helper()
	session, stamp := identitytest.Session(t, f.Pool, m.PersonID, tenancy.ID(plat.TenantID))
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID: m.PersonID, TenantID: plat.TenantID, TenantSlug: tenancy.PlatformSlug,
		MembershipID: m.MembershipID, SecurityStamp: stamp,
		IsPlatform: true, Permissions: perms, FamilyID: session,
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return tok
}
