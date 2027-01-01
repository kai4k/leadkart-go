// Package seedtest is the identity adapters' typed test support: the bulk seeds and the table reads the
// integration tests need and no repository exposes, each a sqlc statement (sql/seed_audit_and_login_device.sql). It
// takes the DBTX of the connection it runs on, so a gate seeds as the schema owner.
package seedtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func id(t testing.TB, s string) pgtype.UUID {
	t.Helper()
	u, err := uuid.Parse(s)
	must(t, err)
	return pgconv.PgUUID(u)
}

// AuditActorFeedMembership writes one active membership.
func AuditActorFeedMembership(ctx context.Context, t testing.TB, d db.DBTX, member, person, tenant string) {
	t.Helper()
	must(t, db.New(d).SeedAuditActorFeedMembership(ctx, db.SeedAuditActorFeedMembershipParams{ID: id(t, member), PersonID: id(t, person), TenantID: id(t, tenant)}))
}

// AuditActorFeedBulk seeds the actor feed's statistics: 3,000 memberships of thirty companies, 30,000
// audit rows beside them, and 3,000 rows of the gated company, a thirtieth of them by person.
func AuditActorFeedBulk(ctx context.Context, t testing.TB, d db.DBTX, tenant, person string) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedAuditActorFeedMemberships(ctx))
	must(t, q.SeedAuditActorFeedCompanyEntries(ctx))
	must(t, q.SeedAuditActorFeedGatedCompanyEntries(ctx, db.SeedAuditActorFeedGatedCompanyEntriesParams{PersonID: id(t, person), TenantID: id(t, tenant)}))
}

// LoginDeviceBulk seeds 60,000 counter rows and 60,000 trust rows.
func LoginDeviceBulk(ctx context.Context, t testing.TB, d db.DBTX) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedLoginDeviceFailureRows(ctx))
	must(t, q.SeedLoginDeviceTrustRows(ctx))
}

// HomePeople seeds a company of 3,000 members (a tenth inactive) beside twenty of 200, with their persons.
func HomePeople(ctx context.Context, t testing.TB, d db.DBTX, tenant string) {
	t.Helper()
	q := db.New(d)
	must(t, q.SeedHomePersons(ctx))
	must(t, q.SeedHomeMemberships(ctx, id(t, tenant)))
}

// ReportsTo points a membership at a manager with no guard (run it on a replica session).
func ReportsTo(ctx context.Context, t testing.TB, d db.DBTX, member, manager string) {
	t.Helper()
	must(t, db.New(d).SeedMembershipReportsTo(ctx, db.SeedMembershipReportsToParams{ID: id(t, member), ReportsTo: id(t, manager)}))
}

// DeviceFailure is one browser's counter row.
type DeviceFailure struct {
	FailedCount  int32
	LastFailedAt time.Time
	LockedUntil  time.Time
}

// DeviceFailureRow reads one browser's counter row; false when it has none.
func DeviceFailureRow(ctx context.Context, t testing.TB, d db.DBTX, member string, key []byte) (DeviceFailure, bool) {
	t.Helper()
	r, err := db.New(d).ReadLoginDeviceFailureRow(ctx, db.ReadLoginDeviceFailureRowParams{MembershipID: id(t, member), DeviceKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceFailure{}, false
	}
	must(t, err)
	return DeviceFailure{FailedCount: r.FailedCount, LastFailedAt: r.LastFailedAt.Time, LockedUntil: r.LockedUntil.Time}, true
}

// DeviceFailureKeys are the digests stored for a login.
func DeviceFailureKeys(ctx context.Context, t testing.TB, d db.DBTX, member string) [][]byte {
	t.Helper()
	keys, err := db.New(d).ReadLoginDeviceFailureKeys(ctx, id(t, member))
	must(t, err)
	return keys
}

// DeviceFailureCount counts a login's counter rows.
func DeviceFailureCount(ctx context.Context, t testing.TB, d db.DBTX, member string) int {
	t.Helper()
	n, err := db.New(d).CountLoginDeviceFailureRows(ctx, id(t, member))
	must(t, err)
	return int(n)
}

// DeviceTrustCount counts a login's trust rows.
func DeviceTrustCount(ctx context.Context, t testing.TB, d db.DBTX, member string) int {
	t.Helper()
	n, err := db.New(d).CountLoginDeviceTrustRows(ctx, id(t, member))
	must(t, err)
	return int(n)
}

// DeviceFailureColumns are the counter table's column names, in order.
func DeviceFailureColumns(ctx context.Context, t testing.TB, d db.DBTX) []string {
	t.Helper()
	cols, err := db.New(d).ListLoginDeviceFailureColumns(ctx)
	must(t, err)
	return cols
}

// MayDeleteEmailChangeRequests is whether the role holds DELETE on the email-change requests.
func MayDeleteEmailChangeRequests(ctx context.Context, t testing.TB, d db.DBTX, role string) bool {
	t.Helper()
	may, err := db.New(d).ReadEmailChangeRequestsDeletePrivilege(ctx, role)
	must(t, err)
	return may
}

// PhantomRow is a phantom counter's key and the row as JSON.
type PhantomRow struct {
	Key  []byte
	JSON string
}

// PhantomRowsAt are the phantom rows counted once at one instant.
func PhantomRowsAt(ctx context.Context, t testing.TB, d db.DBTX, at time.Time) []PhantomRow {
	t.Helper()
	rows, err := db.New(d).ListPhantomLoginFailureRowsAt(ctx, pgconv.PgRequiredTimestamp(at))
	must(t, err)
	out := make([]PhantomRow, len(rows))
	for i, r := range rows {
		out[i] = PhantomRow{Key: r.Key, JSON: r.RowJson}
	}
	return out
}

// PhantomRowCount counts the phantom counter's rows.
func PhantomRowCount(ctx context.Context, t testing.TB, d db.DBTX) int {
	t.Helper()
	n, err := db.New(d).CountPhantomLoginFailureRows(ctx)
	must(t, err)
	return int(n)
}
