//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

func casualLeave(t *testing.T, r *adapters.LeaveTypeRepository, tenant tenancy.ID) leavetype.Snapshot {
	t.Helper()
	lt, err := leavetype.New(leavetype.ID(uuid.NewString()), tenant, leavetype.Rules{Code: "CL", Name: "Casual leave", Paid: true, YearlyQuotaHalfDays: 24}, stamp)
	require.NoError(t, err)
	require.NoError(t, r.Add(t.Context(), lt))
	return lt.Snapshot()
}

func apply(t *testing.T, r *adapters.LeaveAccountRepository, lt leavetype.Snapshot, member string, day int) (leaveaccount.RequestID, error) {
	t.Helper()
	id := leaveaccount.RequestID(uuid.NewString())
	span := leaveaccount.Span{From: date(3, day), To: date(3, day), FromHalf: leaveaccount.Full, ToHalf: leaveaccount.Full}
	err := r.UpdateByKeys(context.WithoutCancel(t.Context()), lt.TenantID, member, 2027, leaveaccount.ID(uuid.NewString()),
		func(a *leaveaccount.Account) (bool, error) {
			return true, a.Apply(leaveaccount.Application{ID: id, Span: span, HalfDays: 2}, lt, stamp)
		})
	return id, err
}

func adjust(t *testing.T, r *adapters.LeaveAccountRepository, lt leavetype.Snapshot, member string, halfDays int) {
	t.Helper()
	require.NoError(t, r.UpdateByKeys(t.Context(), lt.TenantID, member, 2027, leaveaccount.ID(uuid.NewString()),
		func(a *leaveaccount.Account) (bool, error) {
			return true, a.Adjust(leaveaccount.EntryID(uuid.NewString()), lt.ID, halfDays, "test", uuid.NewString(), stamp)
		}))
}

// SQL-contract: the unique account key and overlap read under concurrent first applications.
func TestLeaveAccountRepository_TwoFirstAppliesForOneDateFileOnce(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	lt := casualLeave(t, adapters.NewLeaveTypeRepository(pool, tx), tenant)
	r := adapters.NewLeaveAccountRepository(pool, tx)
	member := uuid.NewString()
	lt.Unlimited = true // no account exists yet, so no balance either
	require.Equal(t, 1, race(t, leaveaccount.ErrOverlaps, func() error {
		_, err := apply(t, r, lt, member, 1)
		return err
	}))
}

// SQL-contract: UpdateByID locks the account row, so two approvals one balance covers cannot both land.
func TestLeaveAccountRepository_ConcurrentApprovalsNeverOverdraw(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, tx, tenant := company(t)
	lt := casualLeave(t, adapters.NewLeaveTypeRepository(pool, tx), tenant)
	r := adapters.NewLeaveAccountRepository(pool, tx)
	member := uuid.NewString()
	adjust(t, r, lt, member, 4)
	first, err := apply(t, r, lt, member, 1)
	require.NoError(t, err)
	second, err := apply(t, r, lt, member, 2)
	require.NoError(t, err)
	adjust(t, r, lt, member, -2)

	account, _, _, err := r.GetRequestKeys(ctx, tenant, first)
	require.NoError(t, err)
	approve := func(ctx context.Context, id leaveaccount.RequestID, entered func()) error {
		return r.UpdateByID(ctx, tenant, account, func(a *leaveaccount.Account) (bool, error) {
			entered()
			return true, a.Approve(id, lt, uuid.NewString(), stamp)
		})
	}
	// The first approval holds its row lock inside a transaction whose backend the test can name.
	firstIn, release, proceeded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		firstDone <- tx.WithinTenantTx(ctx, tenant, func(ctx context.Context) error {
			held, _ := pg.TxFromContext(ctx)
			holder <- held.Conn().PgConn().PID()
			return approve(ctx, first, func() {
				close(firstIn)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		})
	}()
	<-firstIn
	go func() { secondDone <- approve(ctx, second, func() { close(proceeded) }) }()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%people.leave_accounts%FOR UPDATE%", <-holder, proceeded)
	close(release)
	require.NoError(t, queued)

	a, b := <-firstDone, <-secondDone
	require.NoError(t, a)
	require.ErrorIs(t, b, leaveaccount.ErrInsufficientBalance)
}
