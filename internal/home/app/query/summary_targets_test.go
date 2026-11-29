package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// The tests run on 2026-11-24 (business day 24 of 30); October has 31 days.

func TestOwnerHome_SalesTarget_PaceAgainstLastMonthAndTheGoal(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330,
		// 100 on each of October's first 24 days, then 200 on November 1 and 50 on November 24
		byDay: append(append(daysOf(0, 24, 100), homefacts.DayIndexAmount{Day: 31, Paise: 200}), homefacts.DayIndexAmount{Day: 31 + 23, Paise: 50}),
		goals: map[string]int64{"m1": 650000, "m2": 350000},
	}
	s := ask(t, o, &fakeLeads{}, query.KindOwner, "orders.orders.read_all")
	w := s.Widgets.SalesTarget
	require.NotNil(t, w)
	require.Equal(t, "2026-11", w.Period)
	require.Equal(t, 24, w.Day)
	require.Equal(t, 30, w.Days)
	require.EqualValues(t, 2400, w.PreviousPacePaise, "October's first 24 days")
	require.Len(t, w.Series, 24)
	require.EqualValues(t, 200, w.Series[0], "cumulative from the first day")
	require.EqualValues(t, 250, w.Series[23])
	require.EqualValues(t, 250, w.SoldPaise)
	require.NotNil(t, w.GoalPaise)
	require.EqualValues(t, 1000000, *w.GoalPaise, "the sum of the targets in scope")
	require.True(t, o.gotMembers[0].All, "the owner's goal is the whole company's")
}

func TestOwnerHome_SalesTarget_NoGoalWhileNoTargetIsSet(t *testing.T) {
	t.Parallel()
	s := ask(t, &fakeOrders{offset: 330}, &fakeLeads{}, query.KindOwner, "orders.orders.read_all")
	require.NotNil(t, s.Widgets.SalesTarget)
	require.Nil(t, s.Widgets.SalesTarget.GoalPaise, "absent, never zero")
	require.NotContains(t, string(mustJSON(t, s.Widgets.SalesTarget)), "goal_paise", "not on the wire")
}

func TestRepHome_Target_IsTheCallersOwn_AndAbsentWithoutOne(t *testing.T) {
	t.Parallel()
	rep := "22222222-2222-2222-2222-222222222222"
	own, err := leadscope.Resolve(t.Context(), nil, tenantID, leadscope.Input{MembershipID: rep})
	require.NoError(t, err)
	run := func(o *fakeOrders) query.Summary {
		s, err := handler(o, &fakeLeads{}, &fakeAssigned{}).Handle(t.Context(), query.Query{
			TenantID: tenantID, MembershipID: rep, Kind: query.KindRep, Has: has("orders.orders.read"), Scope: own, Tier: "own",
		})
		require.NoError(t, err)
		return s
	}
	s := run(&fakeOrders{offset: 330, goals: map[string]int64{rep: 650000}, memberSales: map[string]int64{rep: 510000}})
	require.Equal(t, &query.Target{Period: "2026-11", SoldPaise: 510000, TargetPaise: 650000, DaysLeft: 6}, s.Widgets.Target)
	require.Nil(t, s.Widgets.TeamPerformance, "a rep with no team has no team card")

	require.Nil(t, run(&fakeOrders{offset: 330, memberSales: map[string]int64{rep: 510000}}).Widgets.Target, "no target, no card")
}

func TestRepHome_ATeamCaller_SeesTheirTeamAgainstTargets(t *testing.T) {
	t.Parallel()
	mgr, a := "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	o := &fakeOrders{offset: 330,
		sellers: []homefacts.SellerSale{{MembershipID: a, SoldPaise: 400}},
		goals:   map[string]int64{a: 900},
	}
	names := &fakeIdentity{names: map[string]homefacts.MemberName{a: {PersonID: "p-a", Name: "Asha"}}}
	scope, err := leadscope.Resolve(t.Context(), fakeTeam{a}, tenantID, leadscope.Input{MembershipID: mgr, Team: true})
	require.NoError(t, err)
	s, err := handlerFull(deps{o: o, id: names}).Handle(t.Context(), query.Query{
		TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "identity.users.view"), Scope: scope, Tier: "team",
	})
	require.NoError(t, err)
	require.NotNil(t, s.Widgets.TeamPerformance)
	require.Len(t, s.Widgets.TeamPerformance.Items, 1)
	item := s.Widgets.TeamPerformance.Items[0]
	require.Equal(t, "Asha", item.Name)
	require.NotNil(t, item.TargetPaise)
	require.EqualValues(t, 900, *item.TargetPaise)
	require.False(t, o.gotMembers[0].All, "a team caller's goals are their team's")
}

func TestRepHome_TargetsToSet_FromDay25_CountsTheTeamWithoutNextMonthsTarget(t *testing.T) {
	t.Parallel()
	mgr, a, b := "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333", "44444444-4444-4444-4444-444444444444"
	scope, err := leadscope.Resolve(t.Context(), fakeTeam{a, b}, tenantID, leadscope.Input{MembershipID: mgr, Team: true})
	require.NoError(t, err)
	ask := func(day int) query.Summary {
		o := &fakeOrders{offset: 330, goals: map[string]int64{a: 100}} // only Asha has next month's target
		h := query.NewSummaryHandler(query.Deps{
			Orders: o, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: &fakeAssigned{}, Dispatch: &fakeDispatch{},
			Inventory: &fakeInventory{}, Reminders: &fakeReminders{}, Identity: &fakeIdentity{},
			Now: func() time.Time { return time.Date(2026, 11, day, 5, 0, 0, 0, time.UTC) },
		})
		s, err := h.Handle(t.Context(), query.Query{
			TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "orders.targets.manage"), Scope: scope, Tier: "team",
		})
		require.NoError(t, err)
		return s
	}
	require.Empty(t, ask(24).Widgets.Today.Items, "not before day 25")
	today := ask(26).Widgets.Today
	require.NotNil(t, today)
	require.Len(t, today.Items, 1)
	require.Equal(t, "targets_to_set", today.Items[0].Kind)
	require.EqualValues(t, 1, *today.Items[0].Subject.Items, "Bina has none; Asha has; the caller is never counted")
}

// fakeTeam is a reporting tree: the member and the reports it names.
type fakeTeam []string

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, member string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: member, Active: true}}
	for _, id := range f {
		out = append(out, hierarchy.Node{ID: id, Active: true, Depth: 1})
	}
	return out, nil
}

func daysOf(from, n int, paise int64) []homefacts.DayIndexAmount {
	out := make([]homefacts.DayIndexAmount, 0, n)
	for i := range n {
		out = append(out, homefacts.DayIndexAmount{Day: from + i, Paise: paise})
	}
	return out
}
