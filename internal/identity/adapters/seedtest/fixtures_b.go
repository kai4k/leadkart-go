package seedtest

// The second set of identity test support (sql/seed_support_b.sql): the handover, oldest-pending, holder and
// reporting-tree bulk seeds, a few constraint probes, and the fixtures identitytest builds on.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

func ids(t testing.TB, in []string) []pgtype.UUID {
	t.Helper()
	out := make([]pgtype.UUID, len(in))
	for i, s := range in {
		out[i] = id(t, s)
	}
	return out
}

// LatestHandovers seeds the handover gate's three tables (each statement runs on d).
func LatestHandovers(ctx context.Context, t testing.TB, d db.DBTX) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedLatestHandovers(ctx))
	must(t, q.SeedLatestHandoverRetries(ctx))
	must(t, q.SeedLatestHandoverResults(ctx))
}

// OldestPending seeds the oldest-pending gate for the company, its manager and the other companies.
func OldestPending(ctx context.Context, t testing.TB, d db.DBTX, tenant, manager string) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedOldestPendingRequests(ctx, id(t, tenant)))
	must(t, q.SeedOldestPendingOtherRequests(ctx))
	must(t, q.SeedOldestPendingMemberships(ctx, db.SeedOldestPendingMembershipsParams{TenantID: id(t, tenant), ManagerID: id(t, manager)}))
	must(t, q.SeedOldestPendingRoles(ctx, id(t, tenant)))
	must(t, q.SeedOldestPendingCompanyAssignments(ctx, id(t, tenant)))
	must(t, q.SeedOldestPendingOtherAssignments(ctx))
}

// HolderGate seeds the role-holders gate's four tables.
func HolderGate(ctx context.Context, t testing.TB, d db.DBTX) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedHolderRoles(ctx))
	must(t, q.SeedHolderMemberships(ctx))
	must(t, q.SeedHolderAssignments(ctx))
	must(t, q.SeedHolderOverrides(ctx))
}

// HolderCountGate seeds the holder-count gate's memberships and assignments.
func HolderCountGate(ctx context.Context, t testing.TB, d db.DBTX) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedHolderCountMemberships(ctx))
	must(t, q.SeedHolderCountAssignments(ctx))
}

// MemberPersons writes one person per id.
func MemberPersons(ctx context.Context, t testing.TB, d db.DBTX, persons []string) {
	t.Helper()
	must(t, db.New(d).SeedMemberPersons(ctx, ids(t, persons)))
}

// ActiveMembers writes active memberships of the company: members[i] is person persons[i].
func ActiveMembers(ctx context.Context, t testing.TB, d db.DBTX, tenant string, members, persons []string) {
	t.Helper()
	must(t, db.New(d).SeedActiveMembers(ctx, db.SeedActiveMembersParams{TenantID: id(t, tenant), MemberIds: ids(t, members), PersonIds: ids(t, persons)}))
}

// MembershipsReportsTo sets members[i] to report to managers[i] in one statement.
func MembershipsReportsTo(ctx context.Context, t testing.TB, d db.DBTX, members, managers []string) {
	t.Helper()
	must(t, db.New(d).SeedMembershipsReportsTo(ctx, db.SeedMembershipsReportsToParams{MemberIds: ids(t, members), ManagerIds: ids(t, managers)}))
}

// ReportsToGuard turns the reports_to guard trigger off or on, for a fixture that must write a shape it refuses.
func ReportsToGuard(ctx context.Context, t testing.TB, d db.DBTX, on bool) {
	t.Helper()
	if on {
		must(t, db.New(d).SeedReportsToGuardOn(ctx))
		return
	}
	must(t, db.New(d).SeedReportsToGuardOff(ctx))
}

// MembershipMobile writes a mobile past the aggregate and answers the database's verdict.
func MembershipMobile(ctx context.Context, d db.DBTX, mobile string, member pgtype.UUID) error {
	return db.New(d).SeedMembershipMobile(ctx, db.SeedMembershipMobileParams{Mobile: mobile, ID: member})
}

// MembershipMobileSetByAdmin sets the admin-set flag past the aggregate and answers the database's verdict.
func MembershipMobileSetByAdmin(ctx context.Context, d db.DBTX, member pgtype.UUID) error {
	return db.New(d).SeedMembershipMobileSetByAdmin(ctx, member)
}

// RefreshTokenXmins maps each token of the family to its xmin.
func RefreshTokenXmins(ctx context.Context, t testing.TB, d db.DBTX, family string) map[string]string {
	t.Helper()
	rows, err := db.New(d).ReadRefreshTokenXmins(ctx, id(t, family))
	must(t, err)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Xmin
	}
	return out
}

// GUC reads a setting of the session, "" when it was never set.
func GUC(ctx context.Context, d db.DBTX, name string) (string, error) {
	return db.New(d).ReadGUC(ctx, name)
}

// FailDividingByZero runs a read that fails on demand.
func FailDividingByZero(ctx context.Context, d db.DBTX) error {
	return db.New(d).FailDividingByZero(ctx)
}

// SavedViewsBulk seeds 20,000 views of the company, the first 40 of the owner.
func SavedViewsBulk(ctx context.Context, t testing.TB, d db.DBTX, tenant, owner, listKey string) {
	t.Helper()
	must(t, db.New(d).SeedSavedViewsBulk(ctx, db.SeedSavedViewsBulkParams{TenantID: id(t, tenant), OwnerID: id(t, owner), ListKey: listKey}))
}

// ForeignSavedViewDefault writes a default naming a view the company does not hold and answers the database's verdict.
func ForeignSavedViewDefault(ctx context.Context, t testing.TB, d db.DBTX, listKey, view string) error {
	t.Helper()
	return db.New(d).SeedForeignSavedViewDefault(ctx, db.SeedForeignSavedViewDefaultParams{ListKey: listKey, ViewID: id(t, view)})
}

// TenantsBySlug counts the companies of the slug.
func TenantsBySlug(ctx context.Context, t testing.TB, d db.DBTX, slug string) int {
	t.Helper()
	n, err := db.New(d).CountTenantsBySlug(ctx, slug)
	must(t, err)
	return int(n)
}

// EnsureLogin gives a membership with no login one (a fresh stamp, no password).
func EnsureLogin(ctx context.Context, d db.DBTX, person, tenant string) error {
	var p, tn pgtype.UUID
	if err := p.Scan(person); err != nil {
		return err
	}
	if err := tn.Scan(tenant); err != nil {
		return err
	}
	return db.New(d).FixtureEnsureLogin(ctx, db.FixtureEnsureLoginParams{PersonID: p, TenantID: tn})
}

// LoginStamp answers the security stamp of the person's login in the company.
func LoginStamp(ctx context.Context, d db.DBTX, person, tenant string) (string, error) {
	var p, tn pgtype.UUID
	if err := p.Scan(person); err != nil {
		return "", err
	}
	if err := tn.Scan(tenant); err != nil {
		return "", err
	}
	return db.New(d).FixtureLoginStamp(ctx, db.FixtureLoginStampParams{PersonID: p, TenantID: tn})
}

// OpenSession answers the person's current session in the company when it is still open (pgx.ErrNoRows when not).
func OpenSession(ctx context.Context, d db.DBTX, person, tenant string) (string, error) {
	var p pgtype.UUID
	if err := p.Scan(person); err != nil {
		return "", err
	}
	return db.New(d).FixtureOpenSession(ctx, db.FixtureOpenSessionParams{TenantKey: tenant, PersonID: p})
}

// OpenNewSession writes a family row and points the person's current session in the company at it.
func OpenNewSession(ctx context.Context, d db.DBTX, person, tenant string) (string, error) {
	var p pgtype.UUID
	if err := p.Scan(person); err != nil {
		return "", err
	}
	return db.New(d).FixtureOpenNewSession(ctx, db.FixtureOpenNewSessionParams{TenantKey: tenant, PersonID: p})
}

// ClearMustChangePassword clears the flag on every login of the email and answers how many changed.
func ClearMustChangePassword(ctx context.Context, d db.DBTX, email string) (int64, error) {
	return db.New(d).FixtureClearMustChangePassword(ctx, email)
}

// SetPermissionRequestPermission rewrites the stored permission name and answers how many rows changed.
func SetPermissionRequestPermission(ctx context.Context, d db.DBTX, request, permission string) (int64, error) {
	var r pgtype.UUID
	if err := r.Scan(request); err != nil {
		return 0, err
	}
	return db.New(d).FixtureSetPermissionRequestPermission(ctx, db.FixtureSetPermissionRequestPermissionParams{Permission: permission, ID: r})
}

// CountFamilyTokens counts the token rows of the family holding the token with this hash.
func CountFamilyTokens(ctx context.Context, d db.DBTX, tokenHash string) (int64, error) {
	return db.New(d).FixtureCountFamilyTokens(ctx, tokenHash)
}

// RestoreTemporaryPassword makes the login's password temporary again and answers how many rows changed.
func RestoreTemporaryPassword(ctx context.Context, d db.DBTX, membership string, expiresAt time.Time) (int64, error) {
	var m pgtype.UUID
	if err := m.Scan(membership); err != nil {
		return 0, err
	}
	return db.New(d).FixtureRestoreTemporaryPassword(ctx, db.FixtureRestoreTemporaryPasswordParams{ExpiresAt: pgconv.PgRequiredTimestamp(expiresAt), MembershipID: m})
}

// CountPersonsWithEmail counts the persons holding the address.
func CountPersonsWithEmail(ctx context.Context, d db.DBTX, email string) (int64, error) {
	return db.New(d).FixtureCountPersonsWithEmail(ctx, email)
}

// CountMfaFactors counts the person's live and revoked second factors.
func CountMfaFactors(ctx context.Context, d db.DBTX, person string) (live, revoked int64, err error) {
	var p pgtype.UUID
	if err := p.Scan(person); err != nil {
		return 0, 0, err
	}
	r, err := db.New(d).FixtureCountMfaFactors(ctx, p)
	return r.Live, r.Revoked, err
}

// CountUsedRecoveryCodes counts the spent recovery codes of the person's factors.
func CountUsedRecoveryCodes(ctx context.Context, d db.DBTX, person string) (int64, error) {
	var p pgtype.UUID
	if err := p.Scan(person); err != nil {
		return 0, err
	}
	return db.New(d).FixtureCountUsedRecoveryCodes(ctx, p)
}

// SettlePassword ages the password of every login of the email past the lockout window and answers how many changed.
func SettlePassword(ctx context.Context, d db.DBTX, email string) (int64, error) {
	return db.New(d).FixtureSettlePassword(ctx, email)
}
