//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//
//	pgtest container (per-package); pgxpool internal conn timeouts +
//	package-level `task ci:test:int -timeout=15m` already bound execution.
//	Per-test context.WithTimeout would be belt-and-suspenders against the
//	shared-pool + parallel-with-RLS canon shape.
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062 — adapter integration
// tests are SQL-contract-only; business-rule + state-machine coverage
// lives in membershiptest.FakeRepository unit tests):
//
//   - A person may be Active in several tenants (ADR 0079): a second Active
//     row in another tenant is accepted, ListActiveForPerson lists both
//     (tenant order) and GetActiveForPersonInTenant answers each tenant's.
//   - SQLSTATE 23505 from the unique index uq_memberships_person_tenant
//     (a second membership in the same tenant, any status) → ErrAlreadyMember.
//   - RLS policy enforcement — cross-tenant GetByID returns ErrNotFound.
//   - ListActiveForPerson runs under BYPASSRLS (platform scope, no
//     tenant GUC bound) so it reads across tenants before any tenant ctx
//     exists.
//   - Multi-table write in same tx: role_assignments + permission_overrides
//   - profile child-table rows survive Add → GetByID hydration.
//   - Composite FK fk_role_assignments_same_tenant rejects cross-tenant
//     role IDs (declarative cross-tenant safety per ADR 0058).
package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// testNow is the deterministic clock used by all test fixtures in this package.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// seedTenant and seedPerson are shared test helpers wired the same way
// the production composition root wires them.
func seedTenant(t *testing.T, repo *adapters.TenantRepository) *tenant.Tenant {
	t.Helper()
	id := tenancy.ID(ids.NewV7().String())
	// UUIDv7 leading chars are timestamp-derived; use the trailing random
	// portion to avoid slug collisions on rapid test starts.
	full := ids.NewV7().String()
	s, err := slug.New("ten-" + full[len(full)-8:])
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, _ := email.New("admin@example.test")
	tn, err := tenant.New(id, s, "Acme Pharma Pvt Ltd", "Acme", addr, testNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatalf("seedTenant Add: %v", err)
	}
	return tn
}

func seedPerson(t *testing.T, repo *adapters.PersonRepository, addr string) *person.Person {
	t.Helper()
	p := newPerson(t, addr)
	if err := repo.Add(t.Context(), p); err != nil {
		t.Fatalf("seedPerson: %v", err)
	}
	return p
}

// TestMembershipRepository shares one database between its cases, which run one at a time and seed what they read.
func TestMembershipRepository(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// SQL-contract (ADR 0079): a person Active in one tenant may be Active in another;
	// ListActiveForPerson lists both by tenant and GetActiveForPersonInTenant answers
	// each tenant's own, and nothing for a tenant where the person is not Active.
	t.Run("Add_ActiveInTwoTenants", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		tenants := adapters.NewTenantRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)

		tnA := seedTenant(t, tenants)
		tnB := seedTenant(t, tenants)
		tnC := seedTenant(t, tenants)
		p := seedPerson(t, persons, "two-"+ids.NewV7().String()+"@example.test")

		mA, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tnA.ID(), memberid.ID(""), testNow)
		if err := memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tnA.ID().String())), mA); err != nil {
			t.Fatalf("Add A: %v", err)
		}
		mB, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tnB.ID(), memberid.ID(""), testNow)
		if err := memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tnB.ID().String())), mB); err != nil {
			t.Fatalf("Add B while Active in A: %v", err)
		}

		got, err := memberships.ListActiveForPerson(t.Context(), p.ID())
		if err != nil {
			t.Fatalf("ListActiveForPerson: %v", err)
		}
		want := []memberid.ID{mA.ID(), mB.ID()}
		if tnB.ID() < tnA.ID() {
			want = []memberid.ID{mB.ID(), mA.ID()}
		}
		if len(got) != 2 || got[0].ID() != want[0] || got[1].ID() != want[1] {
			t.Fatalf("ListActiveForPerson: %d rows, want %v in tenant order", len(got), want)
		}
		for _, c := range []struct {
			tn   tenancy.ID
			want memberid.ID
		}{{tnA.ID(), mA.ID()}, {tnB.ID(), mB.ID()}} {
			m, err := memberships.GetActiveForPersonInTenant(t.Context(), c.tn, p.ID())
			if err != nil || m.ID() != c.want {
				t.Fatalf("GetActiveForPersonInTenant(%s): %v, %v; want %s", c.tn, m, err, c.want)
			}
		}
		if _, err := memberships.GetActiveForPersonInTenant(t.Context(), tnC.ID(), p.ID()); !errors.Is(err, membership.ErrNotFound) {
			t.Fatalf("a tenant without the person: %v, want ErrNotFound", err)
		}
	})
	// SQL-contract: SQLSTATE 23505 from uq_memberships_person_tenant (one membership per person
	// per tenant, whatever its status) → ErrAlreadyMember, the conflict a caller answers 409 with,
	// never a 500 (re-review 2 OOS-A).
	t.Run("Add_SecondInTheSameTenant_ReturnsErrAlreadyMember", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		tenants := adapters.NewTenantRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)

		tn := seedTenant(t, tenants)
		p := seedPerson(t, persons, "again-"+ids.NewV7().String()+"@example.test")
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		first, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		if err := memberships.Add(ctx, first); err != nil {
			t.Fatalf("first Add: %v", err)
		}
		if err := memberships.UpdateByID(ctx, tn.ID(), first.ID(), func(m *membership.Membership) (bool, error) {
			return true, m.MarkLeft("left", membership.HandoverPlan{}, testNow)
		}); err != nil {
			t.Fatalf("Deactivate: %v", err)
		}

		second, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		if err := memberships.Add(ctx, second); !errors.Is(err, membership.ErrAlreadyMember) {
			t.Fatalf("a second membership in the same tenant: got %v, want ErrAlreadyMember", err)
		}
	})
	// SQL-contract: RLS isolation — cross-tenant GetByID returns ErrNotFound.
	t.Run("GetByID_OutsideTenantScope_NotFound", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		tenants := adapters.NewTenantRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)

		tnA := seedTenant(t, tenants)
		tnB := seedTenant(t, tenants)
		p := seedPerson(t, persons, faketest.New(t).Email("isolation"))

		mA, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tnA.ID(), memberid.ID(""), testNow)
		ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.ID().String()))
		if err := memberships.Add(ctxA, mA); err != nil {
			t.Fatalf("Add: %v", err)
		}

		// Tenant B's scope — RLS hides the row.
		ctxB := tenancy.WithID(t.Context(), tenancy.ID(tnB.ID().String()))
		_, err := memberships.GetByID(ctxB, tnB.ID(), mA.ID())
		if !errors.Is(err, membership.ErrNotFound) {
			t.Fatalf("expected ErrNotFound (RLS isolation), got %v", err)
		}
	})
	// SQL-contract: MarkLeft rewrites the status column (not a soft-delete), so the row leaves
	// the partial index of Active memberships: the physical row state via an adapter-bypass
	// SELECT, then the adapter's own reads (no Active membership in that tenant any more).
	t.Run("UpdateByID_MarkLeftRewritesStatus", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		tenants := adapters.NewTenantRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)

		tnA := seedTenant(t, tenants)
		p := seedPerson(t, persons, faketest.New(t).Email("rotate"))

		// Active in tenant A.
		mA, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tnA.ID(), memberid.ID(""), testNow)
		ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.ID().String()))
		if err := memberships.Add(ctxA, mA); err != nil {
			t.Fatalf("Add A: %v", err)
		}

		// Deactivate in A.
		err := memberships.UpdateByID(ctxA, tnA.ID(), mA.ID(), func(m *membership.Membership) (bool, error) {
			if err := m.MarkLeft("job change", membership.HandoverPlan{}, testNow); err != nil {
				return false, err
			}
			return true, nil
		})
		if err != nil {
			t.Fatalf("Deactivate: %v", err)
		}

		// SQL-contract part 1: direct SELECT via OWNER DSN proves the UPDATE
		// wrote status='left' (freeing the partial-index slot).
		ownerConn, openErr := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
		if openErr != nil {
			t.Fatalf("open owner conn: %v", openErr)
		}
		defer func() { _ = ownerConn.Close(context.WithoutCancel(t.Context())) }()
		physical, err := db.New(ownerConn).GetMembershipByID(t.Context(), pgconv.PgUUID(uuid.MustParse(mA.ID().String())))
		if err != nil {
			t.Fatalf("direct read of the physical row: %v", err)
		}
		if physical.Status != "left" {
			t.Fatalf("physical row status: got %q want %q — MarkLeft didn't update the status column", physical.Status, "left")
		}

		// SQL-contract part 2: no Active membership of the person is left.
		if _, err := memberships.GetActiveForPersonInTenant(t.Context(), tnA.ID(), p.ID()); !errors.Is(err, membership.ErrNotFound) {
			t.Fatalf("GetActiveForPersonInTenant after MarkLeft: %v, want ErrNotFound", err)
		}
		if active, err := memberships.ListActiveForPerson(t.Context(), p.ID()); err != nil || len(active) != 0 {
			t.Fatalf("ListActiveForPerson after MarkLeft: %d, %v; want none", len(active), err)
		}
	})
	// SQL-contract: ListActiveForPerson runs without a tenant GUC bound;
	// the adapter opens under BYPASSRLS so it can scan across tenants.
	t.Run("ListActiveForPerson_BypassesRLS", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		tenants := adapters.NewTenantRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)

		tn := seedTenant(t, tenants)
		p := seedPerson(t, persons, faketest.New(t).Email("login"))

		mA, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		if err := memberships.Add(ctx, mA); err != nil {
			t.Fatalf("Add: %v", err)
		}

		// ctx has no tenant — ListActiveForPerson reads across tenants.
		got, err := memberships.ListActiveForPerson(t.Context(), p.ID())
		if err != nil {
			t.Fatalf("ListActiveForPerson: %v", err)
		}
		if len(got) != 1 || got[0].ID() != mA.ID() {
			t.Fatalf("id round-trip: got %d rows, want %q", len(got), mA.ID())
		}
	})
	// SQL-contract: Add writes role_assignments, permission_overrides, and
	// profile in the same transaction as the membership row; GetByID hydrates
	// all child tables.
	t.Run("Add_PersistsChildTablesInSameTx", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		rolesRepo := adapters.NewRoleRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		tn := seedTenant(t, tenants)
		p := seedPerson(t, persons, faketest.New(t).Email("task18-add"))

		// Composite FK requires real role IDs in the same tenant.
		r1 := newRole(t, tn.ID(), "Sales")
		r2 := newRole(t, tn.ID(), "Manager")
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		if err := rolesRepo.Add(ctx, r1); err != nil {
			t.Fatalf("Add r1: %v", err)
		}
		if err := rolesRepo.Add(ctx, r2); err != nil {
			t.Fatalf("Add r2: %v", err)
		}

		// Membership with role assignments, a granted override, a revoked override,
		// and non-empty profile fields.
		m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
		if err != nil {
			t.Fatalf("membership.New: %v", err)
		}
		if err := m.AssignRole(r1.ID(), testNow); err != nil {
			t.Fatalf("AssignRole r1: %v", err)
		}
		if err := m.AssignRole(r2.ID(), testNow); err != nil {
			t.Fatalf("AssignRole r2: %v", err)
		}
		grantP := permission.FromConstant(permission.IdentityPermissions.Roles.Assign)
		revokeP := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
		if err := m.GrantPermission(grantP, time.Time{}, testNow); err != nil {
			t.Fatalf("GrantPermission: %v", err)
		}
		if err := m.RevokePermission(revokeP, testNow); err != nil {
			t.Fatalf("RevokePermission: %v", err)
		}
		if err := m.UpdateProfile("Senior Sales Lead", "South Region", "On call", testNow); err != nil {
			t.Fatalf("UpdateProfile: %v", err)
		}

		if err := memberships.Add(ctx, m); err != nil {
			t.Fatalf("Add membership: %v", err)
		}

		// GetByID proves the SQL fan-out write+read round-trip is intact.
		// State-machine semantics are covered by membershiptest.FakeRepository.
		got, err := memberships.GetByID(ctx, tn.ID(), m.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if len(got.RoleAssignments()) != 2 {
			t.Fatalf("RoleAssignments hydrated: got %d want 2", len(got.RoleAssignments()))
		}
		if len(got.GrantedPermissions()) != 1 {
			t.Fatalf("GrantedPermissions hydrated: got %d want 1", len(got.GrantedPermissions()))
		}
		if len(got.RevokedPermissions()) != 1 {
			t.Fatalf("RevokedPermissions hydrated: got %d want 1", len(got.RevokedPermissions()))
		}
		if got.Designation() == "" || got.Department() == "" || got.StatusMessage() == "" {
			t.Fatalf("profile columns not hydrated: %q %q %q",
				got.Designation(), got.Department(), got.StatusMessage())
		}
	})
	// SQL-contract: composite FK fk_role_assignments_same_tenant rejects a
	// role_id from another tenant (declarative cross-tenant safety, ADR 0058).
	t.Run("Add_RejectsCrossTenantRoleAssignment", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		rolesRepo := adapters.NewRoleRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		tnA := seedTenant(t, tenants)
		tnB := seedTenant(t, tenants)
		p := seedPerson(t, persons, faketest.New(t).Email("cross-tenant"))

		// Role from Tenant B assigned to Membership in Tenant A — must fail.
		rB := newRole(t, tnB.ID(), "ForeignRole")
		ctxB := tenancy.WithID(t.Context(), tenancy.ID(tnB.ID().String()))
		if err := rolesRepo.Add(ctxB, rB); err != nil {
			t.Fatalf("Add rB: %v", err)
		}

		m, _ := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tnA.ID(), memberid.ID(""), testNow)
		_ = m.AssignRole(rB.ID(), testNow) // arch-test:ignore-err - test fixture setup

		ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.ID().String()))
		err := memberships.Add(ctxA, m)
		if err == nil {
			t.Fatalf("Add: expected schema-level rejection of cross-tenant role assignment")
		}
	})
	// SQL-contract: ListHoldingRole returns every membership of the tenant (any
	// status) that holds the role, hydrated, and nothing from another tenant or
	// another role (the role-in-use rule of DeleteRole, ADR 0069 A5).
	t.Run("ListHoldingRole_ActiveAndInactiveHoldersOnly", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		rolesRepo := adapters.NewRoleRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		tn, other := seedTenant(t, tenants), seedTenant(t, tenants)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		held, unheld := newRole(t, tn.ID(), "Held"), newRole(t, tn.ID(), "Unheld")
		for _, r := range []*role.Role{held, unheld} {
			if err := rolesRepo.Add(ctx, r); err != nil {
				t.Fatalf("Add role: %v", err)
			}
		}
		add := func(email string, roles ...*role.Role) *membership.Membership {
			p := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			for _, r := range roles {
				if err := m.AssignRole(r.ID(), testNow); err != nil {
					t.Fatalf("AssignRole: %v", err)
				}
			}
			if err := memberships.Add(ctx, m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			return m
		}
		active := add(faketest.New(t).Email("holder-active"), held)
		inactive := add(faketest.New(t).Email("holder-inactive"), held, unheld)
		add(faketest.New(t).Email("not-a-holder"), unheld)
		if err := memberships.UpdateByID(ctx, tn.ID(), inactive.ID(), func(m *membership.Membership) (bool, error) {
			return true, m.MarkLeft("left", membership.HandoverPlan{}, testNow)
		}); err != nil {
			t.Fatalf("Deactivate: %v", err)
		}

		got, err := memberships.ListHoldingRole(ctx, tn.ID(), held.ID())
		if err != nil {
			t.Fatalf("ListHoldingRole: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("holders = %d, want 2 (active and inactive)", len(got))
		}
		status := map[memberid.ID]membership.Status{}
		for _, m := range got {
			status[m.ID()] = m.Status()
			if len(m.RoleAssignments()) == 0 {
				t.Errorf("holder %s not hydrated", m.ID())
			}
		}
		if status[active.ID()] != membership.StatusActive || status[inactive.ID()] != membership.StatusLeft {
			t.Errorf("holder statuses = %v", status)
		}
		// RLS: another tenant's scope sees no holders of this tenant's role.
		otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
		none, err := memberships.ListHoldingRole(otherCtx, other.ID(), held.ID())
		if err != nil || len(none) != 0 {
			t.Errorf("cross-tenant holders = %d, %v; want none", len(none), err)
		}
	})
	// SQL-contract: GetByIDs reads the given memberships in one call; an id with no
	// row (or of another tenant, hidden by RLS) is simply absent.
	t.Run("GetByIDs_PresentIdsOnly", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		tn, other := seedTenant(t, tenants), seedTenant(t, tenants)
		add := func(tid tenancy.ID, email string) memberid.ID {
			pe := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), pe.ID(), tid, "", testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m); err != nil {
				t.Fatalf("Add: %v", err)
			}
			return m.ID()
		}
		a, b := add(tn.ID(), faketest.New(t).Email("gbi-a")), add(tn.ID(), faketest.New(t).Email("gbi-b"))
		foreign := add(other.ID(), faketest.New(t).Email("gbi-c"))
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		got, err := memberships.GetByIDs(ctx, tn.ID(), []memberid.ID{a, b, foreign, memberid.ID(ids.NewV7().String())})
		if err != nil || len(got) != 2 {
			t.Fatalf("GetByIDs = %d rows, %v; want the 2 present ids of the tenant", len(got), err)
		}
		if none, err := memberships.GetByIDs(ctx, tn.ID(), nil); err != nil || len(none) != 0 {
			t.Fatalf("GetByIDs(nil) = %v, %v; want nothing", none, err)
		}
	})
	// SQL-contract: ListReportingLinks returns the managers and direct reports of
	// the given memberships (any status), never the given ones themselves, never a
	// bystander, and nothing of another tenant. The result size follows the reporting
	// lines, not the tenant (hierarchy round 6).
	t.Run("ListReportingLinks_ManagersAndReportsOnly", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		memberships := adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		tn, other := seedTenant(t, tenants), seedTenant(t, tenants)
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		add := func(email string, manager memberid.ID) memberid.ID {
			p := seedPerson(t, persons, email)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
			if err != nil {
				t.Fatalf("membership.New: %v", err)
			}
			if err := memberships.Add(ctx, m); err != nil {
				t.Fatalf("Add membership: %v", err)
			}
			if manager != "" {
				if err := memberships.UpdateByID(ctx, tn.ID(), m.ID(), func(x *membership.Membership) (bool, error) {
					return true, x.AssignManager(manager, testNow)
				}); err != nil {
					t.Fatalf("AssignManager: %v", err)
				}
			}
			return m.ID()
		}
		boss := add(faketest.New(t).Email("links-boss"), "")
		holderA := add(faketest.New(t).Email("links-a"), boss)
		holderB := add(faketest.New(t).Email("links-b"), boss)
		reportOfA := add(faketest.New(t).Email("links-ra"), holderA)
		grandReport := add(faketest.New(t).Email("links-gr"), reportOfA)
		add(faketest.New(t).Email("links-bystander"), "")
		bystanderUnderBoss := add(faketest.New(t).Email("links-sibling"), boss)
		_ = bystanderUnderBoss

		got, err := memberships.ListReportingLinks(ctx, tn.ID(), []memberid.ID{holderA, holderB})
		if err != nil {
			t.Fatalf("ListReportingLinks: %v", err)
		}
		have := map[memberid.ID]bool{}
		for _, m := range got {
			have[m.ID()] = true
		}
		if len(got) != 2 || !have[boss] || !have[reportOfA] {
			t.Fatalf("links of {A, B} = %v, want exactly the shared manager and A's report", have)
		}
		if have[holderA] || have[holderB] || have[grandReport] {
			t.Errorf("the given members or a second-degree report came back: %v", have)
		}
		if none, err := memberships.ListReportingLinks(ctx, tn.ID(), nil); err != nil || len(none) != 0 {
			t.Errorf("no ids: %d rows, %v; want none", len(none), err)
		}
		otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
		if cross, err := memberships.ListReportingLinks(otherCtx, other.ID(), []memberid.ID{holderA}); err != nil || len(cross) != 0 {
			t.Errorf("cross-tenant links = %d, %v; want none (RLS)", len(cross), err)
		}
	})
}
