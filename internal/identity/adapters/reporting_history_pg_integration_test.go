//go:build integration

//
// SQL-CONTRACT COVERAGE (ADR 0076 L12): an appended row round-trips with its nullable fields, the
// list is newest first and keyset-paged, a tenant sees only its own rows, a row cannot name a
// member of another company (the composite foreign keys), and the rows ride the caller's transaction.
// arch-test:no-timeout-needed — each test is a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0076 L12): an appended row round-trips with its nullable fields, the
// list is newest first and keyset-paged, a tenant sees only its own rows, a row cannot name a
// member of another company (the composite foreign keys), and the rows ride the caller's transaction.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedHistoryMember adds a person and an active membership of tn.
func seedHistoryMember(t *testing.T, persons *adapters.PersonRepository, members *adapters.MembershipRepository, tn tenant.ID) (membership.ID, person.ID) {
	t.Helper()
	addr, err := email.New("rh-" + ids.NewV7().String() + "@example.test")
	require.NoError(t, err)
	p := newPerson(t, addr.String())
	require.NoError(t, persons.Add(t.Context(), p))
	m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn, membership.ID(""), testNow)
	require.NoError(t, err)
	require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m))
	return m.ID(), p.ID()
}

func TestReportingHistoryPG_AppendListAndIsolation(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	hist := adapters.NewReportingHistoryPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.String()))
	ctxB := tenancy.WithID(t.Context(), tenancy.ID(tnB.String()))

	member, _ := seedHistoryMember(t, persons, members, tnA)
	mgr1, _ := seedHistoryMember(t, persons, members, tnA)
	mgr2, _ := seedHistoryMember(t, persons, members, tnA)
	admin, _ := seedHistoryMember(t, persons, members, tnA)
	_, operator := seedHistoryMember(t, persons, members, tnB) // any person: the platform's own

	t0 := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	batch := ids.NewV7().String()
	require.NoError(t, hist.Append(ctxA,
		membership.ReportingChange{TenantID: tnA, MembershipID: member, ManagerID: mgr1, ChangedBy: admin, Reason: "joined", ChangedAt: t0},
		membership.ReportingChange{TenantID: tnA, MembershipID: member, PreviousManagerID: mgr1, ManagerID: mgr2, OperatorPersonID: operator, Reason: "support fix", BatchID: batch, ChangedAt: t0.Add(time.Hour)},
		membership.ReportingChange{TenantID: tnA, MembershipID: member, PreviousManagerID: mgr2, ChangedBy: admin, ChangedAt: t0.Add(2 * time.Hour)},
	))

	future := t0.Add(24 * time.Hour)
	rows, err := hist.ListForMember(ctxA, tnA, member, future, "ffffffff-ffff-ffff-ffff-ffffffffffff", 10)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	// newest first: the clear, the staff replace, the first set
	require.Equal(t, mgr2, rows[0].PreviousManagerID)
	require.True(t, rows[0].ManagerID.IsZero(), "a cleared manager reads back as zero")
	require.Equal(t, admin, rows[0].ChangedBy)
	require.Equal(t, mgr1, rows[1].PreviousManagerID)
	require.Equal(t, mgr2, rows[1].ManagerID)
	require.True(t, rows[1].ChangedBy.IsZero())
	require.Equal(t, operator, rows[1].OperatorPersonID)
	require.True(t, rows[1].ByPlatformStaff())
	require.Equal(t, "support fix", rows[1].Reason)
	require.Equal(t, batch, rows[1].BatchID)
	require.True(t, rows[2].PreviousManagerID.IsZero(), "the first change has no previous manager")
	require.Equal(t, mgr1, rows[2].ManagerID)
	require.True(t, rows[2].ChangedAt.Equal(t0))
	require.NotEmpty(t, rows[2].ID)

	// keyset: one row at a time, strictly past the previous boundary
	var seen []string
	at, id := future, "ffffffff-ffff-ffff-ffff-ffffffffffff"
	for range 5 {
		page, perr := hist.ListForMember(ctxA, tnA, member, at, id, 1)
		require.NoError(t, perr)
		if len(page) == 0 {
			break
		}
		seen = append(seen, page[0].ID)
		at, id = page[0].ChangedAt, page[0].ID
	}
	require.Equal(t, []string{rows[0].ID, rows[1].ID, rows[2].ID}, seen)

	// another company reads nothing of this member, whichever id it asks with
	other, err := hist.ListForMember(ctxB, tnB, member, future, "ffffffff-ffff-ffff-ffff-ffffffffffff", 10)
	require.NoError(t, err)
	require.Empty(t, other)

	// a row naming a member of another company is refused by the foreign keys
	foreign, _ := seedHistoryMember(t, persons, members, tnB)
	err = hist.Append(ctxA, membership.ReportingChange{TenantID: tnA, MembershipID: member, ManagerID: foreign, ChangedAt: t0})
	require.Error(t, err, "a manager of another company must not be storable")
}

// The row rides the caller's transaction: a rollback takes it away with the change.
func TestReportingHistoryPG_JoinsTheAmbientTransaction(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	hist := adapters.NewReportingHistoryPG(pool, tx)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx)).ID()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.String()))
	member, _ := seedHistoryMember(t, persons, members, tn)
	mgr, _ := seedHistoryMember(t, persons, members, tn)

	uow := tx
	boom := context.Canceled
	err := uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		require.NoError(t, hist.Append(ctx, membership.ReportingChange{TenantID: tn, MembershipID: member, ManagerID: mgr, ChangedAt: testNow}))
		return boom
	})
	require.ErrorIs(t, err, boom)
	rows, lerr := hist.ListForMember(ctx, tn, member, testNow.Add(time.Hour), "ffffffff-ffff-ffff-ffff-ffffffffffff", 10)
	require.NoError(t, lerr)
	require.Empty(t, rows, "a rolled-back change leaves no history row")

	require.NoError(t, uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return hist.Append(ctx, membership.ReportingChange{TenantID: tn, MembershipID: member, ManagerID: mgr, ChangedAt: testNow})
	}))
	rows, lerr = hist.ListForMember(ctx, tn, member, testNow.Add(time.Hour), "ffffffff-ffff-ffff-ffff-ffffffffffff", 10)
	require.NoError(t, lerr)
	require.Len(t, rows, 1)
}
