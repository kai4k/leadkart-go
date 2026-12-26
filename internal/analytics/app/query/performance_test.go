package query

import (
	"context"
	"fmt"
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
		SalesTargets: func(context.Context, tenancy.ID, leadscope.Scope, time.Time, time.Time) (map[string]SalesTarget, error) {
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
	// February has not begun, so neither it nor February last year is reported
	require.Len(t, got.Rows, 1)
	require.Len(t, got.Compare, 1)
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

func member(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func sale(member string, day time.Time, paise int64) activity.Fact {
	f := booked(member+day.Format(time.DateOnly), day, paise)
	f.MemberID = member
	return f
}

func TestLeaderboard_PagesThroughTiesInMemberOrderAndBindsTheBasis(t *testing.T) {
	t.Parallel()
	// ids run against the names, so only the id can order the tie
	people := staff{
		{MembershipID: member(1), Name: "cara", Active: true},
		{MembershipID: member(2), Name: "Bo", Active: true},
		{MembershipID: member(3), Name: "abe", Active: true},
		{MembershipID: member(4), Name: "dee", Active: true},
	}
	day := date(2027, 1, 5)
	r := reads([]activity.Fact{
		sale(member(1), day, 500), sale(member(2), day, 500), sale(member(3), day, 500), sale(member(4), day, 900),
	}, people, date(2027, 1, 20))
	ask := GetLeaderboardQuery{
		TenantID: "t", CallerID: member(3), Scope: leadscope.All(), Metric: BoardSales, Board: BoardCompany, PageSize: 2, Names: true,
		Period: reportperiod.Period{From: date(2027, 1, 1), To: date(2027, 1, 31)},
	}

	// as the port does: the basis first, then the cursor under it
	open := func(cursor string) (err error) {
		ask.Basis, err = NewGetLeaderboardHandler(r).Basis(t.Context(), ask.TenantID)
		require.NoError(t, err)
		ask.After, err = pagination.DecodeFor(cursor, LeaderboardBinding(pagination.ListAnalyticsLeaderboard, ask), "", pagination.ValueNum)
		return err
	}
	first, err := NewGetLeaderboardHandler(r).Handle(t.Context(), ask)
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Equal(t, 4, first.Of)
	require.Equal(t, []LeaderboardEntry{
		{Rank: 1, MembershipID: member(4), Name: "dee", Value: 900},
		{Rank: 2, MembershipID: member(1), Name: "cara", Value: 500},
	}, first.Entries)
	require.Equal(t, 2, first.Me.Rank)

	require.NoError(t, open(first.NextCursor))
	rest, err := NewGetLeaderboardHandler(r).Handle(t.Context(), ask)
	require.NoError(t, err)
	require.False(t, rest.HasMore)
	require.Equal(t, []LeaderboardEntry{
		{Rank: 2, MembershipID: member(2), Name: "Bo", Value: 500},
		{Rank: 2, MembershipID: member(3), Name: "abe", Value: 500},
	}, rest.Entries)

	r.Basis = func(context.Context, tenancy.ID) (string, error) { return "billed", nil }
	require.ErrorIs(t, open(first.NextCursor), pagination.ErrInvalidCursor, "the values the cursor orders by changed with the basis")
}

func TestLeaderboard_ClampsThePageSize(t *testing.T) {
	t.Parallel()
	var people staff
	for i := range pagination.MaxPageSize + 1 {
		people = append(people, activitytarget.Member{MembershipID: member(i), Active: true})
	}
	got, err := NewGetLeaderboardHandler(reads(nil, people, date(2027, 1, 20))).Handle(t.Context(), GetLeaderboardQuery{
		TenantID: "t", Scope: leadscope.All(), Metric: BoardCalls, Board: BoardCompany, PageSize: 100_000, Names: true,
		Period: reportperiod.Period{From: date(2027, 1, 1), To: date(2027, 1, 31)},
	})
	require.NoError(t, err)
	require.Len(t, got.Entries, pagination.MaxPageSize)
	require.True(t, got.HasMore)
}

func TestGrowth_BilledSalesAreNetOfCreditNotes(t *testing.T) {
	t.Parallel()
	at := date(2027, 1, 5).Add(6 * time.Hour)
	r := reads([]activity.Fact{
		booked("o", date(2027, 1, 4), 1000),
		{Kind: activity.KindInvoice, Key: "i", RefID: "o", Amount: 1000, At: at},
		{Kind: activity.KindCreditNote, Key: "c", RefID: "o", Amount: 300, At: at},
	}, nil, date(2027, 1, 20))
	r.Basis = func(context.Context, tenancy.ID) (string, error) { return "billed", nil }

	got, err := NewGetGrowthHandler(r).Handle(t.Context(), GetGrowthQuery{TenantID: "t", Months: []time.Time{date(2027, 1, 1)}})

	require.NoError(t, err)
	require.EqualValues(t, 700, got.Totals[GrowthSales])
	require.EqualValues(t, 300, got.Totals[GrowthCredited])
}

func TestScorecards_ComparesARunningPeriodWithTheSameDays(t *testing.T) {
	t.Parallel()
	people := staff{{MembershipID: "a", Name: "Asha", Active: true}}
	h := NewGetScorecardsHandler(reads([]activity.Fact{
		booked("jan", date(2027, 1, 5), 300), booked("dec-in", date(2026, 12, 20), 100), booked("dec-out", date(2026, 12, 21), 7000),
	}, people, date(2027, 1, 20)))
	period := reportperiod.Period{From: date(2027, 1, 1), To: date(2027, 1, 31)}
	before := period.Previous()

	got, err := h.Handle(t.Context(), GetScorecardsQuery{TenantID: "t", Scope: leadscope.All(), Period: period, Compare: &before})

	require.NoError(t, err)
	require.Equal(t, date(2027, 1, 20), got.Through)
	require.Equal(t, &reportperiod.Period{From: date(2026, 12, 1), To: date(2026, 12, 20)}, got.ComparePeriod)
	n := got.Nodes[0]
	require.EqualValues(t, 300, n.Own.OrdersPaise)
	require.EqualValues(t, 100, n.CompareOwn.OrdersPaise)
	require.EqualValues(t, 100, n.CompareTeam.OrdersPaise)
}

func TestLikeForLike(t *testing.T) {
	t.Parallel()
	p := func(from, to time.Time) reportperiod.Period { return reportperiod.Period{From: from, To: to} }
	month := p(date(2027, 3, 1), date(2027, 3, 31))
	for name, c := range map[string]struct {
		current, against, want reportperiod.Period
		today                  time.Time
	}{
		"ended": {month, month.Previous(), month.Previous(), date(2027, 4, 1)},
		"the same days of the month before": {
			month, p(date(2027, 2, 1), date(2027, 2, 28)), p(date(2027, 2, 1), date(2027, 2, 28)), date(2027, 3, 30),
		},
		"the same day a year before": {month, month.PreviousYear(), p(date(2026, 3, 1), date(2026, 3, 10)), date(2027, 3, 10)},
		"as many days when the starts are not months apart": {
			p(date(2027, 3, 10), date(2027, 3, 19)), p(date(2027, 2, 28), date(2027, 3, 9)),
			p(date(2027, 2, 28), date(2027, 3, 2)), date(2027, 3, 12),
		},
	} {
		require.Equal(t, c.want, likeForLike(c.current, c.against, c.today), name)
	}
}

func TestScorecards_TargetsOnlyForWholeMonthsOrMonthToDate(t *testing.T) {
	t.Parallel()
	own, team := int64(100), int64(300)
	r := reads(nil, staff{{MembershipID: "a", Name: "Asha", Active: true}}, date(2027, 1, 20))
	r.SalesTargets = func(context.Context, tenancy.ID, leadscope.Scope, time.Time, time.Time) (map[string]SalesTarget, error) {
		return map[string]SalesTarget{"a": {Own: &own, Team: &team}}, nil
	}
	for name, c := range map[string]struct {
		from, to time.Time
		targets  bool
	}{
		"a whole month":        {date(2026, 12, 1), date(2026, 12, 31), true},
		"a running month":      {date(2027, 1, 1), date(2027, 1, 31), true},
		"month to date":        {date(2027, 1, 1), date(2027, 1, 20), true},
		"stops mid month":      {date(2027, 1, 1), date(2027, 1, 15), false},
		"starts mid month":     {date(2027, 1, 2), date(2027, 1, 31), false},
		"whole months, two":    {date(2026, 11, 1), date(2026, 12, 31), true},
		"past, ends mid month": {date(2026, 11, 1), date(2026, 12, 20), false},
	} {
		got, err := NewGetScorecardsHandler(r).Handle(t.Context(), GetScorecardsQuery{
			TenantID: "t", Scope: leadscope.All(), Period: reportperiod.Period{From: c.from, To: c.to},
		})
		require.NoError(t, err, name)
		require.Equal(t, c.targets, got.HasTargets, name)
		n := got.Nodes[0]
		if !c.targets {
			require.Nil(t, n.OwnPerformance.SalesTargetPaise, name)
			require.Nil(t, n.TeamPerformance.SalesTargetPaise, name)
			continue
		}
		// orders' own roll-up is taken as it is; the two months of the November case are one read
		require.EqualValues(t, 100, *n.OwnPerformance.SalesTargetPaise, name)
		require.EqualValues(t, 300, *n.TeamPerformance.SalesTargetPaise, name)
	}
}
