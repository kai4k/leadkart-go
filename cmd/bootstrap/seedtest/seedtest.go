// Package seedtest holds typed read-side helpers for the bootstrap
// integration test (cmd/bootstrap/seed_integration_test.go).
//
// Why this package exists: see audittest + messagingtest +
// identitytest — the broader rationale is "tests get the same
// typed-helper discipline as production (sqlc + adapters); no raw
// SQL in test files".
//
// The helpers run on any pgx DBTX (a pool or a pgx.Tx), as the owning superuser.
//
// The companion arch test TestArch_NoRawSQLInTests enforces it.
package seedtest

import (
	"context"
	"testing"

	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// GetTenantBySlug returns the tenant row identified by slug. Used
// by the bootstrap test to verify the seed wrote the canonical
// platform-tenant shape.
func GetTenantBySlug(t testing.TB, ctx context.Context, db DB, slug string) (id, gotSlug, status, legalName string) {
	t.Helper()
	r, err := stddb.New(db).GetTenantBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("seedtest.GetTenantBySlug(%s): %v", slug, err)
	}
	return r.ID, r.Slug, r.Status, r.LegalName
}

// CountTenantsBySlug returns the number of identity.tenants rows
// matching the supplied slug. Used by the re-seed idempotency
// assertion ("re-run leaves row count at 1").
func CountTenantsBySlug(t testing.TB, ctx context.Context, db DB, slug string) int64 {
	t.Helper()
	n, err := stddb.New(db).CountTenantsBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("seedtest.CountTenantsBySlug(%s): %v", slug, err)
	}
	return n
}

// GetSeededSuperAdminPerson returns the identity.persons row for
// the seeded super-admin email and the password hash of their platform login (ADR 0079
// amendment: a login is (company, email); "" when there is none). Used by the bootstrap test to
// verify Argon2 hash + first/last name persisted.
func GetSeededSuperAdminPerson(t testing.TB, ctx context.Context, db DB, email string) (id, gotEmail, passwordHash, firstName, lastName string) {
	t.Helper()
	r, err := stddb.New(db).GetSeededSuperAdminPerson(ctx, email)
	if err != nil {
		t.Fatalf("seedtest.GetSeededSuperAdminPerson(%s): %v", email, err)
	}
	return r.ID, r.Email, r.PasswordHash, r.FirstName, r.LastName
}

// GetSuperAdminRole returns the (id, name, is_super_admin,
// is_system_default) tuple for the super-admin role under the
// supplied tenant + role-name.
func GetSuperAdminRole(t testing.TB, ctx context.Context, db DB, tenantID, roleName string) (id, name string, isSuperAdmin, isSystemDefault bool) {
	t.Helper()
	r, err := stddb.New(db).GetActiveRoleByName(ctx, stddb.GetActiveRoleByNameParams{TenantID: tenantID, Name: roleName})
	if err != nil {
		t.Fatalf("seedtest.GetSuperAdminRole(%s, %s): %v", tenantID, roleName, err)
	}
	return r.ID, r.Name, r.IsSuperAdmin, r.IsSystemDefault
}

// DeactivateRole marks the role inactive (roles go inactive, never deleted, ADR 0073), freeing
// its name among active roles. Used to prove the seed never returns an inactive same-name role.
func DeactivateRole(t testing.TB, ctx context.Context, db DB, roleID string) {
	t.Helper()
	if err := stddb.New(db).DeactivateRole(ctx, roleID); err != nil {
		t.Fatalf("seedtest.DeactivateRole(%s): %v", roleID, err)
	}
}

// CountSuperAdminRoles returns the number of identity.roles rows
// flagged as super-admin (active ones: a role is never deleted, ADR 0073). Used by the
// row-count assertion ("seed wrote exactly one super-admin role").
func CountSuperAdminRoles(t testing.TB, ctx context.Context, db DB) int64 {
	t.Helper()
	n, err := stddb.New(db).CountActiveSuperAdminRoles(ctx)
	if err != nil {
		t.Fatalf("seedtest.CountSuperAdminRoles: %v", err)
	}
	return n
}

// GetMembershipForPerson returns the (id, status) for the membership
// row linking the supplied (personID, tenantID) pair.
func GetMembershipForPerson(t testing.TB, ctx context.Context, db DB, personID, tenantID string) (id, status string) {
	t.Helper()
	r, err := stddb.New(db).GetMembershipForPerson(ctx, stddb.GetMembershipForPersonParams{PersonID: personID, TenantID: tenantID})
	if err != nil {
		t.Fatalf("seedtest.GetMembershipForPerson(%s, %s): %v", personID, tenantID, err)
	}
	return r.ID, r.Status
}

// CountRoleAssignmentsForMembershipAndRole returns the number of
// identity.role_assignments rows linking the supplied
// (membershipID, roleID). Used to confirm the role-assignment seed
// landed exactly once.
func CountRoleAssignmentsForMembershipAndRole(t testing.TB, ctx context.Context, db DB, membershipID, roleID string) int64 {
	t.Helper()
	n, err := stddb.New(db).CountRoleAssignmentsForMembershipAndRole(ctx,
		stddb.CountRoleAssignmentsForMembershipAndRoleParams{MembershipID: membershipID, RoleID: roleID})
	if err != nil {
		t.Fatalf("seedtest.CountRoleAssignmentsForMembershipAndRole(%s, %s): %v", membershipID, roleID, err)
	}
	return n
}

// CountAllPersons returns the total identity.persons row count.
func CountAllPersons(t testing.TB, ctx context.Context, db DB) int64 {
	t.Helper()
	n, err := stddb.New(db).CountAllPersons(ctx)
	if err != nil {
		t.Fatalf("seedtest.CountAllPersons: %v", err)
	}
	return n
}

// CountAllMemberships returns the total identity.tenant_memberships
// row count.
func CountAllMemberships(t testing.TB, ctx context.Context, db DB) int64 {
	t.Helper()
	n, err := stddb.New(db).CountAllMemberships(ctx)
	if err != nil {
		t.Fatalf("seedtest.CountAllMemberships: %v", err)
	}
	return n
}

// CountAllRoleAssignments returns the total identity.role_assignments
// row count.
func CountAllRoleAssignments(t testing.TB, ctx context.Context, db DB) int64 {
	t.Helper()
	n, err := stddb.New(db).CountAllRoleAssignments(ctx)
	if err != nil {
		t.Fatalf("seedtest.CountAllRoleAssignments: %v", err)
	}
	return n
}

// GetRoleHierarchyLevel returns the stored hierarchy_level of a role.
func GetRoleHierarchyLevel(t testing.TB, ctx context.Context, db DB, roleID string) int {
	t.Helper()
	level, err := stddb.New(db).GetRoleHierarchyLevel(ctx, roleID)
	if err != nil {
		t.Fatalf("seedtest.GetRoleHierarchyLevel(%s): %v", roleID, err)
	}
	return int(level)
}

// InsertPerson stores a person with the address, as the api would have made one (a company's
// member who is nobody's SuperAdmin). The password hash is their company login's, which this
// person has none of here (ADR 0079 amendment): it is ignored.
func InsertPerson(t testing.TB, ctx context.Context, db DB, id, email, _ string) {
	t.Helper()
	if err := stddb.New(db).InsertCompanyMemberPerson(ctx, stddb.InsertCompanyMemberPersonParams{ID: id, Email: email}); err != nil {
		t.Fatalf("seedtest.InsertPerson(%s): %v", email, err)
	}
}

// DB is what a pgx pool and a pgx.Tx both are: the helpers run on either, so a test can make a
// change inside a transaction it holds open.
type DB = stddb.DBTX

// Execer is the same as DB, kept for the helpers that only change state.
type Execer = DB

// DeactivateMembership marks the membership as left (a leaver: memberships end left, never
// deleted), keeping its role assignments. Used to prove bootstrap never adopts a deactivated
// SuperAdmin.
func DeactivateMembership(t testing.TB, ctx context.Context, db Execer, membershipID string) {
	t.Helper()
	if err := stddb.New(db).LeaveMembership(ctx, membershipID); err != nil {
		t.Fatalf("seedtest.DeactivateMembership(%s): %v", membershipID, err)
	}
}

// BackendPID answers the Postgres backend pid of the connection tx runs on: the holder a lock
// test names to pgtest.RequireQueued.
func BackendPID(t testing.TB, ctx context.Context, tx DB) uint32 {
	t.Helper()
	pid, err := stddb.New(tx).BackendPID(ctx)
	if err != nil {
		t.Fatalf("seedtest.BackendPID: %v", err)
	}
	return uint32(pid) //nolint:gosec // a backend pid is a small positive integer
}

// SuspendPerson sets the person's global suspension (persons are never deleted, ADR 0071); the
// person's memberships and roles are untouched. Used to prove bootstrap never adopts a
// SuperAdmin who cannot sign in.
func SuspendPerson(t testing.TB, ctx context.Context, db Execer, personID string) {
	t.Helper()
	if err := stddb.New(db).SuspendPerson(ctx, personID); err != nil {
		t.Fatalf("seedtest.SuspendPerson(%s): %v", personID, err)
	}
}

// DeactivatePerson sets the person inactive (persons are never deleted, ADR 0071); their
// memberships and roles are untouched. Used to prove bootstrap never adopts a SuperAdmin who
// cannot sign in.
func DeactivatePerson(t testing.TB, ctx context.Context, db Execer, personID string) {
	t.Helper()
	if err := stddb.New(db).DeactivatePerson(ctx, personID); err != nil {
		t.Fatalf("seedtest.DeactivatePerson(%s): %v", personID, err)
	}
}

// PlatformTenantInsertLike is the LIKE pattern that finds bootstrap's platform-tenant insert, the
// statement that waits behind another first run's uncommitted row (pgtest.RequireQueued). It names
// the table only: the lock wait on the holder's pid is what singles out the insert.
const PlatformTenantInsertLike = "%identity.tenants%"

// InsertPlatformTenant inserts the platform tenant row on db (a transaction the test holds open
// to stand for another bootstrap's first run), with the columns bootstrap writes.
func InsertPlatformTenant(t testing.TB, ctx context.Context, db Execer, id string) {
	t.Helper()
	if err := stddb.New(db).InsertPlatformTenant(ctx, id); err != nil {
		t.Fatalf("seedtest.InsertPlatformTenant(%s): %v", id, err)
	}
}

// PlatformSuperAdminIDs returns the ids of the person, membership and platform tenant of the Super Admin
// registered under email.
func PlatformSuperAdminIDs(t testing.TB, ctx context.Context, db DB, email string) (personID, membershipID, tenantID string) {
	t.Helper()
	r, err := stddb.New(db).FindPlatformSuperAdminIDs(ctx, email)
	if err != nil {
		t.Fatalf("seedtest.PlatformSuperAdminIDs(%s): %v", email, err)
	}
	return r.PersonID, r.MembershipID, r.TenantID
}

// AuditRow is an audit row of one action as the bootstrap test reads it: "" stands for NULL ids.
type AuditRow struct {
	UserID, TenantID string
	Succeeded        bool
	Payload          string
}

// AuditRowsByAction returns every audit row written for action.
func AuditRowsByAction(t testing.TB, ctx context.Context, db DB, action string) []AuditRow {
	t.Helper()
	rows, err := stddb.New(db).ListAuditRowsByAction(ctx, action)
	if err != nil {
		t.Fatalf("seedtest.AuditRowsByAction(%s): %v", action, err)
	}
	out := make([]AuditRow, len(rows))
	for i, r := range rows {
		out[i] = AuditRow{UserID: r.UserID, TenantID: r.TenantID, Succeeded: r.Succeeded, Payload: r.Payload}
	}
	return out
}

// LockTenantAuthority takes the tenant's authority advisory lock on tx, as every authority
// command (revoke, deactivate, reactivate) does first: the statement is the one
// cmd/bootstrap uses ([adapters.LockTenantAuthoritySQL]).
func LockTenantAuthority(t testing.TB, ctx context.Context, tx DB, tenantID string) {
	t.Helper()
	if _, err := tx.Exec(ctx, adapters.LockTenantAuthoritySQL, tenantID); err != nil {
		t.Fatalf("seedtest.LockTenantAuthority(%s): %v", tenantID, err)
	}
}
