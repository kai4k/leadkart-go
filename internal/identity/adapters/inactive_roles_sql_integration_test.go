//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
//

package adapters_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ADR 0073 (review G2j M2): the two SQL reads that decide who holds a role's permission and whether
// a tenant has a super-admin filter on is_active. An inactive role confers nothing, so a member
// holding only an inactive role is neither a permission holder nor a super-admin. Mutants: the
// `r.is_active` predicate in permission_holders.sql / memberships.sql replaced by true.
func TestInactiveRole_ConfersNothingInTheHolderAndSuperAdminReads(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	holders := adapters.NewPermissionHolderReader(pool, tx)

	tn := seedTenant(t, tenants)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	perm := permission.IdentityPermissions.Users.View

	// A custom super-admin role (the constructor allows it; system roles cannot be deactivated)
	// carrying one permission, held by an active member.
	r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tn.ID(), "Holder Role", false, 40, true,
		[]*permission.Permission{permission.FromConstant(perm)}, testNow)
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	if err := roles.Add(ctx, r); err != nil {
		t.Fatalf("Add role: %v", err)
	}
	p := seedPerson(t, persons, faketest.New(t).Email("inactive-role-holder"))
	m, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
	if err := m.AssignRole(r.ID(), testNow); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if err := memberships.Add(ctx, m); err != nil {
		t.Fatalf("Add member: %v", err)
	}

	count := func() (holderCount int, superAdmin bool) {
		ids, err := holders.ActiveMembershipsHoldingAny(t.Context(), tn.ID(), []string{perm})
		if err != nil {
			t.Fatalf("ActiveMembershipsHoldingAny: %v", err)
		}
		sa, err := memberships.ExistsActiveSuperAdmin(t.Context(), tn.ID())
		if err != nil {
			t.Fatalf("ExistsActiveSuperAdmin: %v", err)
		}
		return len(ids), sa
	}
	if n, sa := count(); n != 1 || !sa {
		t.Fatalf("control, active role: %d holders, super-admin %v; want 1 and true", n, sa)
	}

	if err := roles.UpdateByID(ctx, tn.ID(), r.ID(), func(loaded *role.Role) (bool, error) {
		return true, loaded.Deactivate("admin", time.Now().UTC())
	}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if n, sa := count(); n != 0 || sa {
		t.Fatalf("inactive role: %d holders, super-admin %v; want 0 and false (it confers nothing)", n, sa)
	}
}

// Re-review RR-M3: the super users of a tenant (the platform tenant's are the only staff who
// decide a staff member's sign-in) are the active members holding a LIVE super-admin role: not
// a holder of an ordinary role, not a leaver, not the holder of a deactivated super-admin role.
func TestActiveSuperUsers_OnlyActiveMembersWithALiveSuperAdminRole(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	holders := adapters.NewPermissionHolderReader(pool, tx)
	tn := seedTenant(t, tenants)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	perm := permission.IdentityPermissions.Users.Update

	newRole := func(name string, super bool) *role.Role {
		r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tn.ID(), name, false, 10, super,
			[]*permission.Permission{permission.FromConstant(perm)}, testNow)
		if err != nil {
			t.Fatalf("role %s: %v", name, err)
		}
		if err := roles.Add(ctx, r); err != nil {
			t.Fatalf("Add role %s: %v", name, err)
		}
		return r
	}
	superRole, plainRole, retiredRole := newRole("Super", true), newRole("Plain", false), newRole("Retired Super", true)
	member := func(addr string, r *role.Role) *membership.Membership {
		p := seedPerson(t, persons, addr)
		m, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		if err := m.AssignRole(r.ID(), testNow); err != nil {
			t.Fatalf("assign: %v", err)
		}
		if err := memberships.Add(ctx, m); err != nil {
			t.Fatalf("Add member: %v", err)
		}
		return m
	}
	super := member(faketest.New(t).Email("super-user"), superRole)
	member(faketest.New(t).Email("plain-holder"), plainRole)
	leaver := member(faketest.New(t).Email("super-leaver"), superRole)
	member(faketest.New(t).Email("retired-super"), retiredRole)
	if err := memberships.UpdateByID(ctx, tn.ID(), leaver.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.MarkLeft("left", membership.HandoverPlan{}, testNow)
	}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if err := roles.UpdateByID(ctx, tn.ID(), retiredRole.ID(), func(loaded *role.Role) (bool, error) {
		return true, loaded.Deactivate("admin", time.Now().UTC())
	}); err != nil {
		t.Fatalf("deactivate role: %v", err)
	}

	got, err := holders.ActiveSuperUsers(t.Context(), tn.ID())
	if err != nil {
		t.Fatalf("ActiveSuperUsers: %v", err)
	}
	if len(got) != 1 || got[0] != super.ID() {
		t.Fatalf("super users %v, want only %s", got, super.ID())
	}
	holding, err := holders.ActiveMembershipsHoldingAny(t.Context(), tn.ID(), []string{perm})
	if err != nil {
		t.Fatalf("ActiveMembershipsHoldingAny: %v", err)
	}
	if slices.Contains(holding, leaver.ID()) || !slices.Contains(holding, super.ID()) {
		t.Fatalf("holders %v, want %s and not the leaver %s", holding, super.ID(), leaver.ID())
	}
}

// The person guard and refresh read one company's roles and members inside a platform-scope
// transaction, where RLS filters nothing: each of these reads must filter on the tenant itself.
func TestTenantReads_StayInTheTenantInsideAPlatformTransaction(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)

	mine, other := seedTenant(t, tenants), seedTenant(t, tenants)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
	r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), other.ID(), "Other Company Role", false, 40, false, nil, testNow)
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	if err := roles.Add(ctx, r); err != nil {
		t.Fatalf("Add role: %v", err)
	}
	p := seedPerson(t, persons, faketest.New(t).Email("other-company-member"))
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), other.ID(), memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("membership: %v", err)
	}
	if err := memberships.Add(ctx, m); err != nil {
		t.Fatalf("Add membership: %v", err)
	}

	err = tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		for name, read := range map[string]func() (int, error){
			"roles.GetByIDs": func() (int, error) {
				got, err := roles.GetByIDs(ctx, mine.ID(), []role.ID{r.ID()})
				return len(got), err
			},
			"roles.GetByIDsIncludingInactive": func() (int, error) {
				got, err := roles.GetByIDsIncludingInactive(ctx, mine.ID(), []role.ID{r.ID()})
				return len(got), err
			},
			"memberships.ListForTenant": func() (int, error) {
				got, err := memberships.ListForTenant(ctx, mine.ID())
				return len(got), err
			},
		} {
			n, err := read()
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if n != 0 {
				t.Errorf("%s of one company answered %d rows of another", name, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
