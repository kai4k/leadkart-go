//go:build integration

// SQL-CONTRACT COVERAGE: attendance day round trip, one-day-per-date index, row lock, keyset list,
// tenant isolation.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

func newDay(t *testing.T, tenant tenancy.ID, member string, on time.Time) *attendance.Day {
	t.Helper()
	d, err := attendance.NewDay(attendance.ID(uuid.NewString()), tenant, member, on, on.Add(5*time.Hour), "field", workdaypolicy.Defaults(), 330)
	require.NoError(t, err)
	return d
}

func TestAttendanceRepository_RoundTripsAndKeepsCompaniesApart(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewAttendanceRepository(pool, tx)
	ctx, member := t.Context(), uuid.NewString()
	day := newDay(t, tenant, member, date(1, 4))
	started := day.Snapshot()
	require.NoError(t, r.Add(ctx, day))

	got, err := r.GetByID(ctx, tenant, started.ID)
	require.NoError(t, err)
	require.Equal(t, started, got.Snapshot(), "an open day has no end")

	require.NoError(t, r.UpdateByID(ctx, tenant, started.ID, func(d *attendance.Day) (bool, error) {
		return true, d.End(started.StartedAt.Add(8*time.Hour), "done")
	}))
	got, err = r.GetByMemberDate(ctx, tenant, member, date(1, 4))
	require.NoError(t, err)
	ended := started
	ended.EndedAt, ended.WorkedMinutes, ended.EndNote = started.StartedAt.Add(8*time.Hour), 480, "done"
	require.Equal(t, ended, got.Snapshot())
	require.Len(t, messagingtest.DrainOutbox(ctx, t, pool), 2, "started and ended commit with their writes")

	other := tenancy.ID(uuid.NewString())
	_, err = r.GetByID(ctx, other, started.ID)
	require.ErrorIs(t, err, attendance.ErrNotFound)
	_, err = r.GetByMemberDate(ctx, other, member, date(1, 4))
	require.ErrorIs(t, err, attendance.ErrNotFound)
	require.ErrorIs(t, r.UpdateByID(ctx, other, started.ID, nil), attendance.ErrNotFound)
	theirs, err := r.ListByMember(ctx, query.ListDaysQuery{TenantID: other, Member: member, From: date(1, 1), To: date(12, 31), PageSize: 10})
	require.NoError(t, err)
	require.Empty(t, theirs.Items)
	_, err = r.GetByID(ctx, tenant, "not-a-uuid")
	require.ErrorIs(t, err, attendance.ErrNotFound)
}

func TestAttendanceRepository_ADayStartsAndEndsOnce(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewAttendanceRepository(pool, tx)
	ctx, member := t.Context(), uuid.NewString()

	require.Equal(t, 1, race(t, attendance.ErrAlreadyStarted, func() error {
		return r.Add(ctx, newDay(t, tenant, member, date(1, 4)))
	}))
	day, err := r.GetByMemberDate(ctx, tenant, member, date(1, 4))
	require.NoError(t, err)
	at := day.Snapshot().StartedAt.Add(time.Hour)
	require.Equal(t, 1, race(t, attendance.ErrAlreadyEnded, func() error {
		return r.UpdateByID(ctx, tenant, day.Snapshot().ID, func(d *attendance.Day) (bool, error) { return true, d.End(at, "") })
	}))
}

func TestAttendanceRepository_ListsOneMembersRangeByDate(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewAttendanceRepository(pool, tx)
	ctx, member := t.Context(), uuid.NewString()
	for _, on := range []int{3, 4, 5, 6} {
		require.NoError(t, r.Add(ctx, newDay(t, tenant, member, date(1, on))))
	}
	require.NoError(t, r.Add(ctx, newDay(t, tenant, uuid.NewString(), date(1, 4))))

	list := func(q query.ListDaysQuery) ([]int, pagination.Page[*attendance.Day]) {
		t.Helper()
		q.TenantID, q.Member, q.From, q.To, q.PageSize = tenant, member, date(1, 4), date(1, 6), 2
		page, err := r.ListByMember(ctx, q)
		require.NoError(t, err)
		days := make([]int, 0, len(page.Items))
		for _, d := range page.Items {
			days = append(days, d.Snapshot().BusinessDate.Day())
		}
		return days, page
	}
	for _, c := range []struct {
		oldestFirst bool
		first, rest []int
		after       int
	}{
		{false, []int{6, 5}, []int{4}, 5},
		{true, []int{4, 5}, []int{6}, 5},
	} {
		days, page := list(query.ListDaysQuery{OldestFirst: c.oldestFirst})
		require.Equal(t, c.first, days)
		require.True(t, page.HasMore)
		require.NotEmpty(t, page.NextCursor)
		days, page = list(query.ListDaysQuery{OldestFirst: c.oldestFirst, Cursor: pagination.Cursor{SortValue: date(1, c.after)}})
		require.Equal(t, c.rest, days)
		require.False(t, page.HasMore)
	}
}
