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
		sellers:     []homefacts.SellerSale{{MembershipID: a, SoldPaise: 400}},
		memberSales: map[string]int64{a: 400, mgr: 50},
		goals:       map[string]int64{a: 900, mgr: 100},
	}
	names := &fakeIdentity{names: map[string]homefacts.MemberName{a: {PersonID: "p-a", Name: "Asha"}, mgr: {PersonID: "p-m", Name: "Manoj"}}}
	scope, err := leadscope.Resolve(t.Context(), fakeTeam{a}, tenantID, leadscope.Input{MembershipID: mgr, Team: true})
	require.NoError(t, err)
	s, err := handlerFull(deps{o: o, id: names}).Handle(t.Context(), query.Query{
		TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "identity.users.view"), Scope: scope, Tier: "team",
	})
	require.NoError(t, err)
	require.NotNil(t, s.Widgets.TeamPerformance)
	require.Len(t, s.Widgets.TeamPerformance.Items, 2)
	item := s.Widgets.TeamPerformance.Items[0] // 400 of 900 is further behind than 50 of 100
	require.Equal(t, "Asha", item.Name)
	require.NotNil(t, item.TargetPaise)
	require.EqualValues(t, 900, *item.TargetPaise)
	require.False(t, o.gotMembers[0].All, "a team caller's goals are their team's")
	// review TGR-M12: the caller's own goal and sales come out of the team's reads
	require.Equal(t, &query.Target{Period: "2026-11", SoldPaise: 50, TargetPaise: 100, DaysLeft: 6}, s.Widgets.Target)
	require.Len(t, o.gotMembers, 1, "one read of the goals")
	require.Len(t, o.gotSales, 1, "one read of the sales")
}

// Review TGR-M13: with targets set, the team card is the members who have one, the furthest behind
// first, each against their own target; one with a target and no sale is shown first, not dropped.
// Without targets it is the best sellers.
func TestTeamCard_WithTargets_IsWhoIsBehind_WithoutIsTheBestSellers(t *testing.T) {
	t.Parallel()
	ids := []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7"}
	named := map[string]homefacts.MemberName{}
	for _, id := range ids {
		named[id] = homefacts.MemberName{PersonID: "p-" + id, Name: "N" + id}
	}
	o := &fakeOrders{offset: 330,
		sellers:     []homefacts.SellerSale{{MembershipID: "m7", SoldPaise: 9000}},
		goals:       map[string]int64{"m1": 1000, "m2": 1000, "m3": 1000, "m4": 1000, "m5": 1000, "m6": 1000},
		memberSales: map[string]int64{"m1": 900, "m2": 100, "m3": 500, "m4": 300, "m5": 700, "m7": 9000},
	}
	s := askWith(t, deps{o: o, id: &fakeIdentity{names: named}}, query.KindOwner, "orders.orders.read", "identity.users.view")
	var got []string
	for _, it := range s.Widgets.TeamPerformance.Items {
		got = append(got, it.PersonID)
		require.NotNil(t, it.TargetPaise, "every row is measured against its target")
	}
	require.Equal(t, []string{"p-m6", "p-m2", "p-m4", "p-m3", "p-m5"}, got, "no sale first, then the smallest share; top five")

	o2 := &fakeOrders{offset: 330, sellers: []homefacts.SellerSale{{MembershipID: "m7", SoldPaise: 9000}}, memberSales: map[string]int64{"m7": 9000}}
	s = askWith(t, deps{o: o2, id: &fakeIdentity{names: named}}, query.KindOwner, "orders.orders.read", "identity.users.view")
	require.Len(t, s.Widgets.TeamPerformance.Items, 1)
	require.Equal(t, "p-m7", s.Widgets.TeamPerformance.Items[0].PersonID)
	require.Nil(t, s.Widgets.TeamPerformance.Items[0].TargetPaise)
}

// Review TGR-I5: the Home reads the sales basis once, with the policy, and hands it to every
// sales fact, so one answer reads one basis.
func TestOwnerHome_EverySalesFactReadsThePolicysBasis(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, basis: "booked"}
	askWith(t, deps{o: o}, query.KindOwner, "orders.orders.read_all", "orders.orders.read", "identity.users.view")
	require.NotEmpty(t, o.gotBases)
	for _, b := range o.gotBases {
		require.Equal(t, "booked", b)
	}
}

func TestRepHome_TargetsToSet_FromDay25_IsOrdersCountForTheCallersReach(t *testing.T) {
	t.Parallel()
	mgr, a := "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	scope, err := leadscope.Resolve(t.Context(), fakeTeam{a}, tenantID, leadscope.Input{MembershipID: mgr, Team: true})
	require.NoError(t, err)
	reach, err := leadscope.ResolveReach(t.Context(), fakeTeam{a}, tenantID, leadscope.ReachInput{MembershipID: mgr, Team: true})
	require.NoError(t, err)
	ask := func(day int, bound bool) (query.Summary, *fakeTargets) {
		targets := &fakeTargets{toSet: 1}
		h := query.NewSummaryHandler(query.Deps{
			Orders: &fakeOrders{offset: 330}, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: &fakeAssigned{}, Dispatch: &fakeDispatch{},
			Inventory: &fakeInventory{}, Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: targets,
			Now: func() time.Time { return time.Date(2026, 11, day, 5, 0, 0, 0, time.UTC) },
		})
		q := query.Query{
			TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "orders.targets.manage"), Scope: scope, Tier: "team",
		}
		if bound {
			q.TargetReach = func(context.Context) (leadscope.Reach, error) { return reach, nil }
		}
		s, err := h.Handle(t.Context(), q)
		require.NoError(t, err)
		return s, targets
	}
	s, targets := ask(24, true)
	require.Empty(t, s.Widgets.Today.Items, "not before day 25")
	require.Zero(t, targets.called.Load(), "nothing is counted before day 25")

	s, targets = ask(26, true)
	require.NotNil(t, s.Widgets.Today)
	require.Len(t, s.Widgets.Today.Items, 1)
	require.Equal(t, "targets_to_set", s.Widgets.Today.Items[0].Kind)
	require.EqualValues(t, 1, *s.Widgets.Today.Items[0].Subject.Items)
	require.Equal(t, []string{"2026-12"}, targets.asked, "next month")
	require.True(t, targets.reach[0].Covers(a, 50), "the caller's own reach")

	s, targets = ask(26, false)
	require.Empty(t, s.Widgets.Today.Items, "no reach bound, nobody to count")
	require.Zero(t, targets.called.Load())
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
