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
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

// Review AUD M-8 (ADR 0087): creating the Super Admin is audited in the same transaction: one
// bootstrap.super_admin_created row in the platform company naming the new person, membership and
// role (never the email or the password). A re-run creates nobody and leaves no second row.
func TestSeedSuperAdmin_CreatingTheSuperAdminIsAudited(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	const address, password = "platform-admin@bootstrap.test", "BootstrapTestPassword!2026"
	for range 2 {
		if err := runOnce(ctx, db, address, password, "Boot", "Strap", true); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	var personID, membershipID, tenantID string
	if err := db.QueryRowContext(ctx, `
		SELECT p.id::text, m.id::text, t.id::text
		FROM   identity.persons p
		JOIN   identity.tenant_memberships m ON m.person_id = p.id
		JOIN   identity.tenants t ON t.id = m.tenant_id AND t.slug = 'platform'
		WHERE  p.email = $1`, address).Scan(&personID, &membershipID, &tenantID); err != nil {
		t.Fatalf("read the Super Admin: %v", err)
	}
	rows, err := db.QueryContext(ctx, `
		SELECT coalesce(user_id::text, ''), coalesce(tenant_id::text, ''), succeeded, payload::text
		FROM   common.audit_log_entry
		WHERE  action = $1`, audit.ActionBootstrapSuperAdminCreated)
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var user, tenantOf, payload string
		var ok bool
		if err := rows.Scan(&user, &tenantOf, &ok, &payload); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if user != "" || tenantOf != tenantID || !ok || !strings.Contains(payload, personID) || !strings.Contains(payload, membershipID) ||
			strings.Contains(payload, address) || strings.Contains(payload, password) {
			t.Errorf("bootstrap row = user %q tenant %q succeeded %v payload %s, want the platform company, the new person and membership, no email or password",
				user, tenantOf, ok, payload)
		}
		got = append(got, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("two bootstrap runs left %d bootstrap.super_admin_created rows, want exactly 1: %v", len(got), got)
	}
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
// email, now someone else's) is refused loudly, and nothing is written: no platform membership,
// no role, no login (a login is (company, email), ADR 0079 amendment of 2026-12-09).
func TestSeedSuperAdmin_RefusesAnExistingPersonWhoIsNotTheSuperAdmin(t *testing.T) {
	const (
		email    = "former-superadmin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := startTestDB(t, ctx)
	seedtest.InsertPerson(t, ctx, db, ids.NewV7().String(), email, "")

	err := runOnce(ctx, db, email, password, "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) {
		t.Fatalf("bootstrap over a person who is not the SuperAdmin: %v, want a refusal naming %s", err, envSuperAdminEmail)
	}
	if n := seedtest.CountAllMemberships(t, ctx, db); n != 0 {
		t.Fatalf("%d memberships after the refusal, want none", n)
	}
	if n := seedtest.CountAllRoleAssignments(t, ctx, db); n != 0 {
		t.Fatalf("%d role assignments after the refusal, want none", n)
	}
	if _, _, hash, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email); hash != "" {
		t.Fatal("the refused bootstrap gave the person a platform login")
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
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID); status != "left" {
		t.Fatalf("the refused bootstrap left the membership %q, want left", status)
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

// Re-review 4 follow-through: an inactive person cannot sign in either, so a SuperAdmin whose
// person is inactive (persons.is_active = false; membership and role untouched) is refused
// loudly, naming the inactive person, and nothing is written.
func TestSeedSuperAdmin_RefusesAnInactiveSuperAdminPerson(t *testing.T) {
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
	seedtest.DeactivatePerson(t, ctx, db, personID)

	err := runOnce(ctx, db, email, password, "Boot", "Strap", true)
	if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) || !strings.Contains(err.Error(), "inactive") {
		t.Fatalf("bootstrap over an inactive SuperAdmin person: %v, want a refusal naming %s and the inactive person", err, envSuperAdminEmail)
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
	db, dsn := startTestDBWithDSN(t, ctx)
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

	done, proceeded := runOnceInBackground(ctx, db, email, password)
	if err := pgtest.RequireQueued(ctx, dsn, "%pg_advisory_xact_lock%", seedtest.BackendPID(t, ctx, revoke), proceeded); err != nil {
		t.Fatalf("bootstrap must queue behind the revoke's platform authority lock (it decided before the revoke, and could undo it): %v", err)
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
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID); status != "left" {
		t.Fatalf("membership %q after the race, want the revoke to stand (left)", status)
	}
}

// Two first runs on an empty database overlap (re-review 5 M3): the other run has inserted the
// platform tenant and not yet committed. This run's insert waits for it, finds the row on
// commit, and must then read it (a new statement, a new snapshot) and carry on with that
// tenant's id: not fail with "no rows".
func TestSeedSuperAdmin_FirstRunOverlappingAnotherFirstRun(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db, dsn := startTestDBWithDSN(t, ctx)
	other, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback() }()
	otherTenant := ids.NewV7().String()
	seedtest.InsertPlatformTenant(t, ctx, other, otherTenant)

	done, proceeded := runOnceInBackground(ctx, db, email, password)
	if err := pgtest.RequireQueued(ctx, dsn, seedtest.PlatformTenantInsertLike, seedtest.BackendPID(t, ctx, other), proceeded); err != nil {
		t.Fatalf("bootstrap must wait for the other first run's uncommitted platform tenant: %v", err)
	}
	if err := other.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bootstrap after the other first run committed: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("bootstrap still waiting after the other first run committed")
	}
	if id, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform"); id != otherTenant {
		t.Fatalf("platform tenant %s, want the other run's %s", id, otherTenant)
	}
	if n := seedtest.CountTenantsBySlug(t, ctx, db, "platform"); n != 1 {
		t.Fatalf("%d platform tenants, want 1", n)
	}
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	if _, status := seedtest.GetMembershipForPerson(t, ctx, db, personID, otherTenant); status != "active" {
		t.Fatalf("SuperAdmin membership %q in the other run's tenant, want active", status)
	}
}

// gatedLock is the API's real authority lock that, once it holds the lock, tells the test and
// waits to be released: the command under test stays inside its transaction, lock held, until
// the test lets it write and commit.
type gatedLock struct {
	inner   *adapters.AuthorityLockPG
	held    chan struct{}
	release chan struct{}
	once    sync.Once
	pid     uint32 // the holder's backend, set before held closes
}

// runOnceInBackground starts a bootstrap run on its own goroutine. The answer arrives on done;
// proceeded closes when the run ends, so a lock test's pgtest.RequireQueued can tell a run that
// went through (the lock under test is missing) from one that queued.
func runOnceInBackground(ctx context.Context, db *sql.DB, email, password string) (done <-chan error, proceeded <-chan struct{}) {
	result := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		result <- runOnce(ctx, db, email, password, "Boot", "Strap", true)
		close(ended)
	}()
	return result, ended
}

func (g *gatedLock) LockTenantAuthority(ctx context.Context, tenantID tenant.ID) error {
	if err := g.inner.LockTenantAuthority(ctx, tenantID); err != nil {
		return err
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		g.pid = tx.Conn().PgConn().PID()
	}
	g.once.Do(func() { close(g.held) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Re-review 4 follow-through (R3 through the API's own path): the API's RevokeUserRole command
// takes the platform authority lock first, as every authority command does. While it holds the
// lock, bootstrap waits (it takes the same lock before the person row); the revocation then
// commits and bootstrap sees it and refuses, never granting the role back.
func TestSeedSuperAdmin_WaitsForTheAPIsRevokeCommandAndRefuses(t *testing.T) {
	const (
		email    = "platform-admin@bootstrap.test"
		password = "BootstrapTestPassword!2026"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db, dsn := startTestDBWithDSN(t, ctx)
	if err := runOnce(ctx, db, email, password, "Boot", "Strap", true); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	tenantID, _, _, _ := seedtest.GetTenantBySlug(t, ctx, db, "platform")
	personID, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, email)
	membershipID, _ := seedtest.GetMembershipForPerson(t, ctx, db, personID, tenantID)
	roleID, _, _, _ := seedtest.GetSuperAdminRole(t, ctx, db, tenantID, "SuperAdmin")
	// The revoking staff member is a second, real platform member (the command re-reads its actor).
	const second = "second-admin@bootstrap.test"
	if err := runOnce(ctx, db, second, password, "Second", "Admin", true); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	secondPerson, _, _, _, _ := seedtest.GetSeededSuperAdminPerson(t, ctx, db, second)
	secondMembership, _ := seedtest.GetMembershipForPerson(t, ctx, db, secondPerson, tenantID)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgx pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	lock := &gatedLock{inner: adapters.NewAuthorityLockPG(), held: make(chan struct{}), release: make(chan struct{})}
	revoke := command.NewRevokeUserRoleHandler(tx, lock, adapters.NewMembershipRepository(pool, tx), adapters.NewRoleRepository(pool, tx),
		adapters.NewPersonRepository(pool, tx), adapters.NewLoginRepository(pool, tx), time.Now)
	rank := authority.RankNone.Int()
	actor, err := authority.NewActor(authority.ActorInput{
		MembershipID: membership.ID(secondMembership), TenantID: tenant.ID(tenantID), Rank: &rank, IsSuperUser: true,
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage},
		OperatorPersonID:     person.ID(secondPerson), PlatformTenantID: tenant.ID(tenantID),
	})
	if err != nil {
		t.Fatalf("actor: %v", err)
	}

	revoked := make(chan error, 1)
	go func() {
		revoked <- revoke.Handle(ctx, command.RevokeUserRoleCommand{
			TenantID: tenant.ID(tenantID), MembershipID: membership.ID(membershipID), RoleID: role.ID(roleID), Actor: actor,
		})
	}()
	select {
	case <-lock.held:
	case err := <-revoked:
		t.Fatalf("the revoke finished before holding the lock: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the revoke never took the platform authority lock")
	}

	done, proceeded := runOnceInBackground(ctx, db, email, password)
	if err := pgtest.RequireQueued(ctx, dsn, "%pg_advisory_xact_lock%", lock.pid, proceeded); err != nil {
		t.Fatalf("bootstrap must queue behind the API's revoke holding the platform authority lock: %v", err)
	}

	close(lock.release)
	if err := <-revoked; err != nil {
		t.Fatalf("the revoke: %v", err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), envSuperAdminEmail) {
			t.Fatalf("bootstrap after the revoke committed: %v, want a refusal naming %s", err, envSuperAdminEmail)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("bootstrap still waiting after the revoke committed")
	}
	if n := seedtest.CountRoleAssignmentsForMembershipAndRole(t, ctx, db, membershipID, roleID); n != 0 {
		t.Fatalf("%d assignments after the race, want the revoke to stand (0)", n)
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
	db, _ := startTestDBWithDSN(t, ctx)
	return db
}

// startTestDBWithDSN is [startTestDB] that also answers the connection string, for a test that
// runs the API's own commands (a pgx pool) against the same database.
func startTestDBWithDSN(t *testing.T, ctx context.Context) (*sql.DB, string) {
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
	return db, dsn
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
