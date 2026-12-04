//go:build integration

// arch-test:no-synctest — the revoke-race test waits on a real Postgres advisory lock held by
// another transaction; no virtual clock reaches it.

package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/leadkart/leadkart-go/cmd/bootstrap/seedtest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
)

// TestSeedSuperAdmin_FreshDatabase exercises the full bootstrap path
// against a real testcontainers Postgres + the canonical migration set.
// Asserts:
//   - All 5 rows land (tenant, person, role, membership, role_assignment)
//   - Tenant slug = "platform", role.is_super_admin = true
//   - Argon2id hash round-trips against the supplied plaintext
//   - Re-running is a free no-op (ON CONFLICT branches do their job)
func TestSeedSuperAdmin_FreshDatabase(t *testing.T) {
	const (
		email     = "platform-admin@bootstrap.test"
		password  = "BootstrapTestPassword!2026"
		firstName = "Boot"
		lastName  = "Strap"
	)

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)

	// 1. First run — seeds 5 rows.
	if err := runOnce(ctx, db, email, password, firstName, lastName, true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	assertSeedState(t, ctx, db, email, password, firstName, lastName)

	// 2. Re-run on already-seeded DB — must be a no-op (no errors,
	//    no duplicate rows). ON CONFLICT branches do the heavy lifting.
	if err := runOnce(ctx, db, email, password, firstName, lastName, true); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	assertSeedState(t, ctx, db, email, password, firstName, lastName)
	assertRowCounts(t, ctx, db, 1)
}

// TestSeedSuperAdmin_RoleUpsertTargetsActiveNameIndex pins the role upsert to the partial
// unique index (tenant_id, name) WHERE is_active: a second seed returns the same active role,
// and an older INACTIVE role of the same name is never returned (a new active one is created).
func TestSeedSuperAdmin_RoleUpsertTargetsActiveNameIndex(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)

	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	tenantID, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	firstID, _, _, _ := seedtest.GetSuperAdminRole(t, ctx, db, tenantID, "SuperAdmin")

	// Idempotent: same id, still one active SuperAdmin.
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	secondID, _, _, _ := seedtest.GetSuperAdminRole(t, ctx, db, tenantID, "SuperAdmin")
	if secondID != firstID {
		t.Errorf("re-seed role id = %s, want %s", secondID, firstID)
	}
	assertRowCounts(t, ctx, db, 1)

	// Deactivate it: the name is free again among active roles. The person whose SuperAdmin role
	// it was is no longer adopted (re-review 3 N2: bootstrap never restores access), so a new
	// address seeds the new role.
	seedtest.DeactivateRole(t, ctx, db, firstID)
	// Re-review 4 R2: the role half of the live-SuperAdmin rule (AND r.is_active): the same
	// address, whose only SuperAdmin role is now inactive, is refused and nothing is written.
	// Removing that condition from the adoption query adopts them again, and fails here.
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err == nil || !strings.Contains(err.Error(), "deactivated") {
		t.Fatalf("bootstrap over a SuperAdmin whose role is inactive: %v, want a refusal naming the deactivation", err)
	}
	if n := seedtest.CountSuperAdminRoles(t, ctx, db); n != 0 {
		t.Fatalf("%d active super-admin roles after the refusal, want none (nothing written)", n)
	}
	const next = "platform-admin-next@bootstrap.test"
	if err := runOnce(ctx, db, next, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("seed with inactive same-name role: %v", err)
	}
	thirdID, _, isSuper, _ := seedtest.GetSuperAdminRole(t, ctx, db, tenantID, "SuperAdmin")
	if thirdID == firstID {
		t.Errorf("seed returned the inactive role %s", firstID)
	}
	if !isSuper {
		t.Errorf("new active role is_super_admin = false, want true")
	}
	if n := seedtest.CountSuperAdminRoles(t, ctx, db); n != 1 {
		t.Errorf("active super-admin roles = %d, want 1", n)
	}
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, next)
	membershipID, _ := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID)
	if assigned := seedtest.CountRoleAssignmentsForMembershipAndRole(t, ctx, db, membershipID, thirdID); assigned != 1 {
		t.Errorf("assignments on the new active role = %d, want 1", assigned)
	}
}

// Re-review 2 RR2-I1: bootstrap attaches an existing person only when they are already the
// platform SuperAdmin. A person who merely has the configured address (the SuperAdmin's old
// email, now a company member's, with a password someone else chose) is refused loudly, and
// nothing is written: no platform membership, no role, their credential untouched.
func TestSeedSuperAdmin_RefusesAnExistingPersonWhoIsNotTheSuperAdmin(t *testing.T) {
	const (
		email    = "former-superadmin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	theirs, err := argon2.Hash("Chosen-By-A-Company-Admin!2026")
	if err != nil {
		t.Fatal(err)
	}
	seedtest.InsertPerson(t, ctx, db, ids.NewV7().String(), email, theirs)

	err = runOnce(ctx, db, email, password, "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) {
		t.Fatalf("bootstrap over a person who is not the SuperAdmin: %v, want a refusal naming %s", err, envSuperAdminEmail)
	}
	if n := seedtest.CountAllMemberships(t, ctx, db); n != 0 {
		t.Fatalf("%d memberships after the refusal, want none", n)
	}
	if n := seedtest.CountAllRoleAssignments(t, ctx, db); n != 0 {
		t.Fatalf("%d role assignments after the refusal, want none", n)
	}
	if _, _, hash, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email); hash != theirs {
		t.Fatal("the refused bootstrap changed the person's credential")
	}
}

// Re-review 3 N2: a SuperAdmin whose platform membership was deactivated is not adopted (the
// role assignment row remains): bootstrap never restores access, so a re-run refuses loudly,
// names the deactivation, and writes nothing.
func TestSeedSuperAdmin_RefusesADeactivatedSuperAdmin(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	tenantID, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	membershipID, _ := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID)
	seedtest.DeactivateMembership(t, ctx, db, membershipID)

	err := runOnce(ctx, db, email, password, "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) || !strings.Contains(err.Error(), "deactivated") {
		t.Fatalf("bootstrap over a deactivated SuperAdmin: %v, want a refusal naming %s and the deactivation", err, envSuperAdminEmail)
	}
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID); status != "inactive" {
		t.Fatalf("the refused bootstrap left the membership %q, want inactive", status)
	}
	if n := seedtest.CountAllPersons(t, ctx, db); n != 1 {
		t.Fatalf("%d persons after the refusal, want the 1 there was", n)
	}
}

// Re-review 4 R1: the "live SuperAdmin" rule includes the person: one who is globally suspended
// cannot sign in, so bootstrap does not report success for them. It refuses loudly, names the
// suspension, and writes nothing.
func TestSeedSuperAdmin_RefusesAGloballySuspendedSuperAdmin(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	tenantID, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	seedtest.SuspendPerson(t, ctx, db, personID)

	err := runOnce(ctx, db, email, password, "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("bootstrap over a globally suspended SuperAdmin: %v, want a refusal naming %s and the suspension", err, envSuperAdminEmail)
	}
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID); status != "active" {
		t.Fatalf("the refused bootstrap changed the membership to %q", status)
	}
	if n := seedtest.CountAllPersons(t, ctx, db); n != 1 {
		t.Fatalf("%d persons after the refusal, want the 1 there was", n)
	}
}

// Re-review 4 R3: bootstrap takes the platform tenant's authority lock before the person row, in
// the order every authority command uses, so a revoke that holds the lock cannot interleave with
// the check and the grant. Here a revoke holds the lock and deactivates the SuperAdmin's
// membership; bootstrap must wait for it (it does not decide first), then see the revocation and
// refuse, instead of granting the assignment back.
func TestSeedSuperAdmin_WaitsForAConcurrentRevokeAndRefuses(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	tenantID, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	membershipID, _ := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID)

	revoke, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = revoke.Rollback() }()
	seedtest.LockTenantAuthority(t, ctx, revoke, tenantID)

	done := make(chan error, 1)
	go func() { done <- runOnce(ctx, db, email, password, "Boot", "Strap", true) }()
	select {
	case err := <-done:
		t.Fatalf("bootstrap finished (%v) while a revoke held the platform authority lock: it decided before the revoke, and could undo it", err)
	case <-time.After(2 * time.Second):
	}

	seedtest.DeactivateMembership(t, ctx, revoke, membershipID)
	if err := revoke.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "deactivated") {
			t.Fatalf("bootstrap after the revoke committed: %v, want a refusal naming the deactivation", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("bootstrap still waiting after the revoke committed")
	}
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID); status != "inactive" {
		t.Fatalf("membership %q after the race, want the revoke to stand (inactive)", status)
	}
}

// Re-review 3 N2: the configured address is canonicalised as the domain does (trimmed, lower
// case), so a differently cased address finds the person who has it: a company member there is
// refused, and no second person differing only by case is created.
func TestSeedSuperAdmin_CanonicalisesTheConfiguredAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	theirs, err := argon2.Hash("Chosen-By-A-Company-Admin!2026")
	if err != nil {
		t.Fatal(err)
	}
	seedtest.InsertPerson(t, ctx, db, ids.NewV7().String(), "founder@bootstrap.test", theirs)

	err = runOnce(ctx, db, " Founder@Bootstrap.TEST ", "BootstrapTestPassword!2026", "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) {
		t.Fatalf("bootstrap at a differently cased address of a company member: %v, want a refusal naming %s", err, envSuperAdminEmail)
	}
	if n := seedtest.CountAllPersons(t, ctx, db); n != 1 {
		t.Fatalf("%d persons after the refusal, want the 1 there was (no case-variant duplicate)", n)
	}
}

// TestSeedSuperAdmin_MissingEnv_NoOp asserts the env-skip contract
// against a real DB (paranoia: confirms no rows leak in when the
// caller hands us empty creds).
func TestSeedSuperAdmin_MissingEnv_NoOp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)

	if err := runOnce(ctx, db, "", "", "", "", false); err != nil {
		t.Fatalf("expected nil on empty env, got %v", err)
	}
	assertRowCounts(t, ctx, db, 0)
}

func assertSeedState(t *testing.T, ctx context.Context, db *sql.DB, email, password, firstName, lastName string) {
	t.Helper()

	// Tenant.
	tenantID, tenantSlug, tenantStatus, legalName := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	if tenantSlug != "platform" {
		t.Errorf("tenant slug = %q, want %q", tenantSlug, "platform")
	}
	if tenantStatus != "active" {
		t.Errorf("tenant status = %q, want active", tenantStatus)
	}
	if legalName != "LeadKart Platform" {
		t.Errorf("tenant legal_name = %q, want LeadKart Platform", legalName)
	}

	// Person — Argon2 hash round-trip.
	personID, _, passwordHash, fname, lname := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	if fname != firstName || lname != lastName {
		t.Errorf("person name = %q %q, want %q %q", fname, lname, firstName, lastName)
	}
	// Verify the hashed password actually decodes against the plain.
	// Direct argon2 verify here so the test catches a future swap of
	// the hashing algorithm at the bootstrap site.
	if err := verifyPassword(t, passwordHash, password); err != nil {
		t.Errorf("password hash round-trip: %v", err)
	}

	// Role — under platform tenant, is_super_admin = true.
	roleID, _, isSuperAdmin, isDefault := seedtest.GetSuperAdminRole(t, ctx, db, tenantID, "SuperAdmin")
	if !isSuperAdmin {
		t.Errorf("role.is_super_admin = false, want true")
	}
	if !isDefault {
		t.Errorf("role.is_system_default = false, want true")
	}
	// Level 0 belongs to the system CompanyOwner role alone; the authority policy ranks
	// every other level-0 role as 1 and migration 20261119000001 re-levels them, so a
	// fresh bootstrap must seed 1 to agree with a migrated environment.
	if level := seedtest.GetRoleHierarchyLevel(t, ctx, db, roleID); level != 1 {
		t.Errorf("SuperAdmin role hierarchy_level = %d, want 1", level)
	}

	// Membership — Person ↔ platform tenant, status active.
	membershipID, membershipStatus := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID)
	if membershipStatus != "active" {
		t.Errorf("membership status = %q, want active", membershipStatus)
	}

	// Role assignment — Membership ↔ Role.
	assigned := seedtest.CountRoleAssignmentsForMembershipAndRole(t, ctx, db, membershipID, roleID)
	if assigned != 1 {
		t.Errorf("role_assignments count = %d, want 1", assigned)
	}
}

func assertRowCounts(t *testing.T, ctx context.Context, db *sql.DB, want int) {
	t.Helper()

	tenants := seedtest.CountTenantsBySlug(t, ctx, db, "platform")
	members := seedtest.CountAllMemberships(t, ctx, db)
	persons := seedtest.CountAllPersons(t, ctx, db)
	roles := seedtest.CountSuperAdminRoles(t, ctx, db)
	assigns := seedtest.CountAllRoleAssignments(t, ctx, db)

	wantInt64 := int64(want)
	if tenants != wantInt64 {
		t.Errorf("platform tenant rows = %d, want %d", tenants, want)
	}
	if persons != wantInt64 {
		t.Errorf("person rows = %d, want %d", persons, want)
	}
	if members != wantInt64 {
		t.Errorf("membership rows = %d, want %d", members, want)
	}
	if roles != wantInt64 {
		t.Errorf("super-admin role rows = %d, want %d", roles, want)
	}
	if assigns != wantInt64 {
		t.Errorf("role_assignment rows = %d, want %d", assigns, want)
	}
}

// startTestDB spins testcontainers Postgres + applies migrations +
// returns a *sql.DB connected as the owning superuser. Bootstrap
// runs as the superuser in production too (it bypasses RLS via
// owner privileges) — the test mirrors that.
func startTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	startCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	c, err := postgres.Run(startCtx,
		"postgres:17-alpine",
		postgres.WithDatabase("leadkart_bootstrap_test"),
		postgres.WithUsername("leadkart"),
		postgres.WithPassword("leadkart_test"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = c.Terminate(ctx)
	})

	dsn, err := c.ConnectionString(startCtx, "sslmode=disable")
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}

	gooseDB, err := goose.OpenDBWithDriver("pgx", dsn)
	if err != nil {
		t.Fatalf("goose open: %v", err)
	}
	if err := pg.EnsureGooseDialect(); err != nil {
		_ = gooseDB.Close()
		t.Fatalf("set dialect: %v", err)
	}
	if err := goose.UpContext(startCtx, gooseDB, resolveBootstrapMigrationsDir(t)); err != nil {
		_ = gooseDB.Close()
		t.Fatalf("goose up: %v", err)
	}
	_ = gooseDB.Close()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(startCtx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	return db
}

func resolveBootstrapMigrationsDir(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// here = .../cmd/bootstrap/seed_integration_test.go
	return filepath.Join(filepath.Dir(here), "..", "..", "migrations")
}

// verifyPassword wraps argon2.Verify so the assertion site stays
// compact + the test reads top-down.
func verifyPassword(t *testing.T, hashed, plain string) error {
	t.Helper()
	return argon2.Verify(plain, hashed)
}
