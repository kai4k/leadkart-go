// arch-test:raw-sql-reason — reads what the bootstrap seed wrote (tenants, roles, the stored credential) straight from the
//   tables, and deactivates a role it must then check: the seed's own rows are the subject and no
//   route returns them.

// Package seedtest holds typed read-side helpers for the bootstrap
// integration test (cmd/bootstrap/seed_integration_test.go).
//
// Why this package exists: see audittest + messagingtest +
// identitytest — the broader rationale is "tests get the same
// typed-helper discipline as production (sqlc + adapters); no raw
// SQL in test files".
//
// The bootstrap test reads from a *sql.DB (rather than pgxpool)
// because cmd/bootstrap itself runs as the database owner via
// database/sql + the goose driver — these helpers mirror that
// shape so the test doesn't have to swap connection types just to
// verify state.
//
// The companion arch test TestArch_NoRawSQLInTests enforces it.
package seedtest

import (
	"context"
	"database/sql"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// GetTenantBySlug returns the tenant row identified by slug. Used
// by the bootstrap test to verify the seed wrote the canonical
// platform-tenant shape.
func GetTenantBySlug(t testing.TB, ctx context.Context, db *sql.DB, slug string) (id, gotSlug, status, legalName string) {
	t.Helper()
	const q = `
		SELECT id, slug, status, legal_name
		FROM   identity.tenants WHERE slug = $1
	`
	if err := db.QueryRowContext(ctx, q, slug).Scan(&id, &gotSlug, &status, &legalName); err != nil {
		t.Fatalf("seedtest.GetTenantBySlug(%s): %v", slug, err)
	}
	return id, gotSlug, status, legalName
}

// CountTenantsBySlug returns the number of identity.tenants rows
// matching the supplied slug. Used by the re-seed idempotency
// assertion ("re-run leaves row count at 1").
func CountTenantsBySlug(t testing.TB, ctx context.Context, db *sql.DB, slug string) int64 {
	t.Helper()
	var n int64
	const q = `SELECT count(*) FROM identity.tenants WHERE slug = $1`
	if err := db.QueryRowContext(ctx, q, slug).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountTenantsBySlug(%s): %v", slug, err)
	}
	return n
}

// GetSeededSuperAdminPerson returns the identity.persons row for
// the seeded super-admin email and the password hash of their platform login (ADR 0079
// amendment: a login is (company, email); "" when there is none). Used by the bootstrap test to
// verify Argon2 hash + first/last name persisted.
func GetSeededSuperAdminPerson(t testing.TB, ctx context.Context, db *sql.DB, email string) (id, gotEmail, passwordHash, firstName, lastName string) {
	t.Helper()
	const q = `
		SELECT p.id, p.email, COALESCE((
		           SELECT l.password_hash
		           FROM   identity.membership_logins l
		           JOIN   identity.tenant_memberships m ON m.id = l.membership_id
		           JOIN   identity.tenants t ON t.id = m.tenant_id AND t.slug = 'platform'
		           WHERE  m.person_id = p.id), ''), p.first_name, p.last_name
		FROM   identity.persons p WHERE p.email = $1
	`
	if err := db.QueryRowContext(ctx, q, email).Scan(&id, &gotEmail, &passwordHash, &firstName, &lastName); err != nil {
		t.Fatalf("seedtest.GetSeededSuperAdminPerson(%s): %v", email, err)
	}
	return id, gotEmail, passwordHash, firstName, lastName
}

// GetSuperAdminRole returns the (id, name, is_super_admin,
// is_system_default) tuple for the super-admin role under the
// supplied tenant + role-name.
func GetSuperAdminRole(t testing.TB, ctx context.Context, db *sql.DB, tenantID, roleName string) (id, name string, isSuperAdmin, isSystemDefault bool) {
	t.Helper()
	const q = `
		SELECT id, name, is_super_admin, is_system_default
		FROM   identity.roles
		WHERE  tenant_id = $1 AND name = $2 AND is_active
	`
	if err := db.QueryRowContext(ctx, q, tenantID, roleName).Scan(&id, &name, &isSuperAdmin, &isSystemDefault); err != nil {
		t.Fatalf("seedtest.GetSuperAdminRole(%s, %s): %v", tenantID, roleName, err)
	}
	return id, name, isSuperAdmin, isSystemDefault
}

// DeactivateRole marks the role inactive (roles go inactive, never deleted, ADR 0073), freeing
// its name among active roles. Used to prove the seed never returns an inactive same-name role.
func DeactivateRole(t testing.TB, ctx context.Context, db *sql.DB, roleID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `UPDATE identity.roles SET is_active = false WHERE id = $1`, roleID); err != nil {
		t.Fatalf("seedtest.DeactivateRole(%s): %v", roleID, err)
	}
}

// CountSuperAdminRoles returns the number of identity.roles rows
// flagged as super-admin (active ones: a role is never deleted, ADR 0073). Used by the
// row-count assertion ("seed wrote exactly one super-admin role").
func CountSuperAdminRoles(t testing.TB, ctx context.Context, db *sql.DB) int64 {
	t.Helper()
	var n int64
	const q = `SELECT count(*) FROM identity.roles WHERE is_super_admin AND is_active`
	if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountSuperAdminRoles: %v", err)
	}
	return n
}

// GetMembershipForPerson returns the (id, status) for the membership
// row linking the supplied (personID, tenantID) pair.
func GetMembershipForPerson(t testing.TB, ctx context.Context, db *sql.DB, personID, tenantID string) (id, status string) {
	t.Helper()
	const q = `
		SELECT id, status FROM identity.tenant_memberships
		WHERE  person_id = $1 AND tenant_id = $2
	`
	if err := db.QueryRowContext(ctx, q, personID, tenantID).Scan(&id, &status); err != nil {
		t.Fatalf("seedtest.GetMembershipForPerson(%s, %s): %v", personID, tenantID, err)
	}
	return id, status
}

// CountRoleAssignmentsForMembershipAndRole returns the number of
// identity.role_assignments rows linking the supplied
// (membershipID, roleID). Used to confirm the role-assignment seed
// landed exactly once.
func CountRoleAssignmentsForMembershipAndRole(t testing.TB, ctx context.Context, db *sql.DB, membershipID, roleID string) int64 {
	t.Helper()
	var n int64
	const q = `
		SELECT count(*) FROM identity.role_assignments
		WHERE  membership_id = $1 AND role_id = $2
	`
	if err := db.QueryRowContext(ctx, q, membershipID, roleID).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountRoleAssignmentsForMembershipAndRole(%s, %s): %v", membershipID, roleID, err)
	}
	return n
}

// CountAllPersons returns the total identity.persons row count.
func CountAllPersons(t testing.TB, ctx context.Context, db *sql.DB) int64 {
	t.Helper()
	var n int64
	const q = `SELECT count(*) FROM identity.persons`
	if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountAllPersons: %v", err)
	}
	return n
}

// CountAllMemberships returns the total identity.tenant_memberships
// row count.
func CountAllMemberships(t testing.TB, ctx context.Context, db *sql.DB) int64 {
	t.Helper()
	var n int64
	const q = `SELECT count(*) FROM identity.tenant_memberships`
	if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountAllMemberships: %v", err)
	}
	return n
}

// CountAllRoleAssignments returns the total identity.role_assignments
// row count.
func CountAllRoleAssignments(t testing.TB, ctx context.Context, db *sql.DB) int64 {
	t.Helper()
	var n int64
	const q = `SELECT count(*) FROM identity.role_assignments`
	if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("seedtest.CountAllRoleAssignments: %v", err)
	}
	return n
}

// GetRoleHierarchyLevel returns the stored hierarchy_level of a role.
func GetRoleHierarchyLevel(t testing.TB, ctx context.Context, db *sql.DB, roleID string) int {
	t.Helper()
	var level int
	if err := db.QueryRowContext(ctx, `SELECT hierarchy_level FROM identity.roles WHERE id = $1`, roleID).Scan(&level); err != nil {
		t.Fatalf("seedtest.GetRoleHierarchyLevel(%s): %v", roleID, err)
	}
	return level
}

// InsertPerson stores a person with the address, as the api would have made one (a company's
// member who is nobody's SuperAdmin). The password hash is their company login's, which this
// person has none of here (ADR 0079 amendment): it is ignored.
func InsertPerson(t testing.TB, ctx context.Context, db *sql.DB, id, email, _ string) {
	t.Helper()
	const q = `
		INSERT INTO identity.persons (id, email, first_name, last_name, is_active, created_at)
		VALUES ($1, $2, 'Company', 'Member', true, now())
	`
	if _, err := db.ExecContext(ctx, q, id, email); err != nil {
		t.Fatalf("seedtest.InsertPerson(%s): %v", email, err)
	}
}

// DeactivateMembership marks the membership as left (a leaver: memberships end left, never
// deleted), keeping its role assignments. Used to prove bootstrap never adopts a deactivated
// SuperAdmin.
func DeactivateMembership(t testing.TB, ctx context.Context, db Execer, membershipID string) {
	t.Helper()
	const q = `UPDATE identity.tenant_memberships SET status = 'left', left_at = now() WHERE id = $1`
	if _, err := db.ExecContext(ctx, q, membershipID); err != nil {
		t.Fatalf("seedtest.DeactivateMembership(%s): %v", membershipID, err)
	}
}

// Execer is what a *sql.DB and a *sql.Tx both are: the helpers that change state run on either,
// so a test can make the change inside a transaction it holds open.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// BackendPID answers the Postgres backend pid of the connection tx runs on: the holder a lock
// test names to pgtest.RequireQueued.
func BackendPID(t testing.TB, ctx context.Context, tx *sql.Tx) uint32 {
	t.Helper()
	var pid int64
	if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("seedtest.BackendPID: %v", err)
	}
	return uint32(pid) //nolint:gosec // a backend pid is a small positive integer
}

// SuspendPerson sets the person's global suspension (persons are never deleted, ADR 0071); the
// person's memberships and roles are untouched. Used to prove bootstrap never adopts a
// SuperAdmin who cannot sign in.
func SuspendPerson(t testing.TB, ctx context.Context, db Execer, personID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `UPDATE identity.persons SET is_globally_suspended = true WHERE id = $1`, personID); err != nil {
		t.Fatalf("seedtest.SuspendPerson(%s): %v", personID, err)
	}
}

// DeactivatePerson sets the person inactive (persons are never deleted, ADR 0071); their
// memberships and roles are untouched. Used to prove bootstrap never adopts a SuperAdmin who
// cannot sign in.
func DeactivatePerson(t testing.TB, ctx context.Context, db Execer, personID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `UPDATE identity.persons SET is_active = false WHERE id = $1`, personID); err != nil {
		t.Fatalf("seedtest.DeactivatePerson(%s): %v", personID, err)
	}
}

// PlatformTenantInsertLike is the LIKE pattern of bootstrap's platform-tenant insert, the
// statement that waits behind another first run's uncommitted row (pgtest.RequireQueued).
const PlatformTenantInsertLike = "%INSERT INTO identity.tenants%"

// InsertPlatformTenant inserts the platform tenant row on db (a transaction the test holds open
// to stand for another bootstrap's first run), with the columns bootstrap writes.
func InsertPlatformTenant(t testing.TB, ctx context.Context, db Execer, id string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at, activated_at)
		VALUES ($1, 'platform', 'LeadKart Platform', 'LeadKart', 'active', now(), now())`, id); err != nil {
		t.Fatalf("seedtest.InsertPlatformTenant(%s): %v", id, err)
	}
}

// LockTenantAuthority takes the tenant's authority advisory lock on tx, as every authority
// command (revoke, deactivate, reactivate) does first: the statement is the one
// cmd/bootstrap uses ([adapters.LockTenantAuthoritySQL]).
func LockTenantAuthority(t testing.TB, ctx context.Context, tx *sql.Tx, tenantID string) {
	t.Helper()
	if _, err := tx.ExecContext(ctx, adapters.LockTenantAuthoritySQL, tenantID); err != nil {
		t.Fatalf("seedtest.LockTenantAuthority(%s): %v", tenantID, err)
	}
}
