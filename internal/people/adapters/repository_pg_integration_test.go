//go:build integration

// SQL-CONTRACT COVERAGE: workday policy and holiday round trips, row lock, one-active-holiday index,
// tenant isolation, outbox rows in the write's transaction.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

var stamp = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func company(t *testing.T) (*pgxpool.Pool, *pg.Transactor, tenancy.ID) {
	t.Helper()
	pool := sharedPG.Pool(t)
	return pool, pg.NewTransactor(pool), tenancy.ID(uuid.NewString())
}

func date(month time.Month, day int) time.Time {
	return time.Date(2027, month, day, 0, 0, 0, 0, time.UTC)
}

// race runs write eight times at once and counts the winners; every loser must answer refusal.
func race(t *testing.T, refusal error, write func() error) (won int) {
	t.Helper()
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = write() })
	}
	wg.Wait()
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		require.ErrorIs(t, err, refusal)
	}
	return won
}

func readPolicy(t *testing.T, r *adapters.PolicyRepository, tenant tenancy.ID) *workdaypolicy.Policy {
	t.Helper()
	p, err := r.GetByID(t.Context(), tenant)
	require.NoError(t, err)
	return p
}

func TestPolicyRepository_RoundTripsAndKeepsCompaniesApart(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewPolicyRepository(pool, tx)
	require.Equal(t, workdaypolicy.Defaults(), readPolicy(t, r, tenant).Settings(), "nothing stored reads as the defaults")

	refused := errors.New("refused")
	require.ErrorIs(t, r.UpdateByID(t.Context(), tenant, func(*workdaypolicy.Policy) (bool, error) { return false, refused }), refused)

	grace, weekly, saturdays := 20, []time.Weekday{time.Friday, time.Sunday}, []int{2, 4}
	require.NoError(t, r.UpdateByID(t.Context(), tenant, func(p *workdaypolicy.Policy) (bool, error) {
		return p.Change(0, workdaypolicy.Changes{LateGraceMinutes: &grace, WeeklyOffWeekdays: &weekly, SaturdayOffWeeks: &saturdays}, stamp)
	}))
	want := workdaypolicy.Defaults()
	want.LateGraceMinutes, want.SaturdayOffWeeks = grace, saturdays
	want.WeeklyOffWeekdays = []time.Weekday{time.Sunday, time.Friday}
	got := readPolicy(t, r, tenant)
	require.Equal(t, int64(1), got.Version())
	require.Equal(t, want, got.Settings())
	require.True(t, got.UpdatedAt().Equal(stamp))
	require.Len(t, messagingtest.DrainOutbox(t.Context(), t, pool), 1, "the change and its event commit together")

	require.Zero(t, readPolicy(t, r, tenancy.ID(uuid.NewString())).Version(), "another company still has the defaults")
}

func TestPolicyRepository_ConcurrentChangesOfOneVersionApplyOnce(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewPolicyRepository(pool, tx)
	change := func(version int64, start int) error {
		return r.UpdateByID(t.Context(), tenant, func(p *workdaypolicy.Policy) (bool, error) {
			return p.Change(version, workdaypolicy.Changes{WorkStartMinute: &start}, stamp)
		})
	}
	// The row exists first: creating it already queues concurrent writers on the key.
	require.NoError(t, change(0, 540))
	require.Equal(t, 1, race(t, workdaypolicy.ErrVersionConflict, func() error { return change(1, 600) }))
}

func addHoliday(t *testing.T, r *adapters.HolidayRepository, tenant tenancy.ID, on time.Time) (holiday.ID, error) {
	t.Helper()
	id := holiday.ID(uuid.NewString())
	h, err := holiday.New(id, tenant, on, "Republic Day", holiday.Public, stamp)
	require.NoError(t, err)
	return id, r.Add(t.Context(), h)
}

func TestHolidayRepository_OneActiveHolidayPerDate(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewHolidayRepository(pool, tx)
	ctx := t.Context()

	first, err := addHoliday(t, r, tenant, date(1, 26))
	require.NoError(t, err)
	_, err = addHoliday(t, r, tenant, date(1, 26))
	require.ErrorIs(t, err, holiday.ErrDateTaken)
	_, err = addHoliday(t, r, tenancy.ID(uuid.NewString()), date(1, 26))
	require.NoError(t, err, "the date is one company's")

	require.NoError(t, r.UpdateByID(ctx, tenant, first, func(h *holiday.Holiday) (bool, error) {
		return h.Deactivate("moved", stamp)
	}))
	_, err = addHoliday(t, r, tenant, date(1, 26))
	require.NoError(t, err, "a deactivated holiday frees its date")
	require.ErrorIs(t, r.UpdateByID(ctx, tenant, first, func(h *holiday.Holiday) (bool, error) {
		return h.Reactivate(stamp), nil
	}), holiday.ErrDateTaken)
}

func TestHolidayRepository_RoundTripsInDateOrderInsideTheCompany(t *testing.T) {
	t.Parallel()
	pool, tx, tenant := company(t)
	r := adapters.NewHolidayRepository(pool, tx)
	ctx := t.Context()

	second, err := addHoliday(t, r, tenant, date(8, 15))
	require.NoError(t, err)
	first, err := addHoliday(t, r, tenant, date(1, 26))
	require.NoError(t, err)
	_, err = addHoliday(t, r, tenant, date(10, 2))
	require.NoError(t, err)
	require.NoError(t, r.UpdateByID(ctx, tenant, first, func(h *holiday.Holiday) (bool, error) {
		if _, err := h.Rename("Gantantra Diwas", stamp); err != nil {
			return false, err
		}
		return h.Deactivate("moved", stamp)
	}))

	got, err := r.ListInRange(ctx, tenant, date(1, 26), date(8, 15))
	require.NoError(t, err)
	require.Len(t, got, 2, "both ends are inside, October is not")
	require.Equal(t, holiday.Snapshot{
		ID: first, TenantID: tenant, OnDate: date(1, 26), Name: "Gantantra Diwas", Kind: holiday.Public, DeactivationReason: "moved",
	}, got[0].Snapshot())
	require.Equal(t, second, got[1].Snapshot().ID)

	other := tenancy.ID(uuid.NewString())
	theirs, err := r.ListInRange(ctx, other, date(1, 1), date(12, 31))
	require.NoError(t, err)
	require.Empty(t, theirs)
	untouched := func(*holiday.Holiday) (bool, error) { return false, errors.New("must not be read") }
	require.ErrorIs(t, r.UpdateByID(ctx, other, first, untouched), holiday.ErrNotFound)
	require.ErrorIs(t, r.UpdateByID(ctx, tenant, holiday.ID("not-a-uuid"), untouched), holiday.ErrNotFound)
}
