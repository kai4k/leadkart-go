package query

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

type staff []activitytarget.Member

func (s staff) Members(context.Context, tenancy.ID, []string, bool) ([]activitytarget.Member, error) {
	return s, nil
}

type noPlans struct{}

func (noPlans) ListByPeriods(context.Context, tenancy.ID, []string) ([]*activitytarget.Plan, error) {
	return nil, nil
}

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func reads(facts []activity.Fact, people staff, today time.Time) Reads {
	return Reads{
		Facts: dayFacts{facts: facts}, Plans: noPlans{}, People: people,
		Sellers: func(_ context.Context, _ tenancy.ID, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Basis: func(context.Context, tenancy.ID) (string, error) { return "booked", nil },
		SalesTargets: func(context.Context, tenancy.ID, leadscope.Scope, time.Time, time.Time) (map[string]int64, error) {
			return nil, nil
		},
		Offset: func(context.Context, tenancy.ID) (int, error) { return 0, nil },
		Now:    func() time.Time { return today.Add(12 * time.Hour) },
	}
}

func booked(key string, day time.Time, paise int64) activity.Fact {
	return activity.Fact{Kind: activity.KindOrderBooked, Key: key, RefID: key, MemberID: "a", Amount: paise, At: day.Add(6 * time.Hour)}
}

func TestGrowth_ComparesARunningMonthWithTheSameDaysOfTheOther(t *testing.T) {
	t.Parallel()
	facts := []activity.Fact{
		booked("jan", date(2027, 1, 5), 300),
		booked("dec-in", date(2026, 12, 20), 100), booked("dec-out", date(2026, 12, 21), 7000),
		booked("lastyear-in", date(2026, 1, 1), 150), booked("lastyear-out", date(2026, 1, 31), 9000),
	}
	h := NewGetGrowthHandler(reads(facts, nil, date(2027, 1, 20)))

	got, err := h.Handle(t.Context(), GetGrowthQuery{
		TenantID: "t",
		Months:   []time.Time{date(2027, 1, 1), date(2027, 2, 1)},
		Compare:  []time.Time{date(2026, 1, 1), date(2026, 2, 1)},
	})

	require.NoError(t, err)
	require.Equal(t, "booked", got.Basis)
	require.EqualValues(t, 300, got.Totals[GrowthSales])
	require.EqualValues(t, 150, got.CompareTotals[GrowthSales])
	require.EqualValues(t, 150, got.Compare[0].Metrics[GrowthSales])
	require.Equal(t, date(2026, 1, 20), got.Compare[0].Through)
	require.Equal(t, date(2027, 1, 20), got.Rows[0].Through)
	require.Zero(t, got.Rows[1].Through)
	require.EqualValues(t, 20_000, *got.MoMBps[GrowthSales])
	require.EqualValues(t, 10_000, *got.YoYBps[GrowthSales])
	require.Equal(t, Compared{
		Current:     reportperiod.Period{From: date(2027, 1, 1), To: date(2027, 1, 20)},
		Against:     reportperiod.Period{From: date(2026, 12, 1), To: date(2026, 12, 20)},
		MonthToDate: true,
	}, got.MoMCompared)
	require.Equal(t, date(2026, 1, 20), got.YoYCompared.Against.To)
	require.Equal(t, []string{"2025-26", "2026-27"}, got.FinancialYears)
}

func TestSameDay(t *testing.T) {
	t.Parallel()
	require.Equal(t, date(2027, 2, 28), sameDay(date(2027, 3, 30), 1), "clipped to a shorter month")
	require.Equal(t, date(2027, 1, 31), sameDay(date(2027, 2, 28), 1), "a month's end compares whole months")
	require.Equal(t, date(2026, 1, 20), sameDay(date(2027, 1, 20), 12))
}

func TestLeaderboard_PagesThroughTiesWithoutSkippingOrRepeating(t *testing.T) {
	t.Parallel()
	ids := []string{
		"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002",
		"00000000-0000-4000-8000-000000000003",
	}
	people := staff{
		{MembershipID: ids[0], Name: "cara", Active: true},
		{MembershipID: ids[1], Name: "Bo", Active: true},
		{MembershipID: ids[2], Name: "abe", Active: true},
	}
	h := NewGetLeaderboardHandler(reads(nil, people, date(2027, 1, 20)))
	ask := GetLeaderboardQuery{
		TenantID: "t", CallerID: ids[0], Scope: leadscope.All(), Metric: BoardCalls, Board: "company", PageSize: 2, Names: true,
		Period: reportperiod.Period{From: date(2027, 1, 1), To: date(2027, 1, 31)},
	}

	first, err := h.Handle(t.Context(), ask)
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Equal(t, 3, first.Of)
	require.Equal(t, []string{"abe", "Bo"}, []string{first.Entries[0].Name, first.Entries[1].Name})

	ask.After, err = pagination.DecodeFor(first.NextCursor, LeaderboardBinding(pagination.ListAnalyticsLeaderboard, ask), "", pagination.ValueNum)
	require.NoError(t, err)
	rest, err := h.Handle(t.Context(), ask)
	require.NoError(t, err)
	require.False(t, rest.HasMore)
	require.Len(t, rest.Entries, 1)
	require.Equal(t, "cara", rest.Entries[0].Name)
	require.Equal(t, 1, rest.Entries[0].Rank)
}
