package query_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
	"github.com/stretchr/testify/require"
)

const (
	qTenant  = tenancy.ID("11111111-1111-1111-1111-111111111111")
	qOwner   = "aaaaaaaa-0000-0000-0000-000000000001"
	qManager = "aaaaaaaa-0000-0000-0000-000000000002"
	qRepA    = "aaaaaaaa-0000-0000-0000-000000000003"
	qRepB    = "aaaaaaaa-0000-0000-0000-000000000004"
	qLeaver  = "aaaaaaaa-0000-0000-0000-000000000005"
	qIdle    = "aaaaaaaa-0000-0000-0000-000000000006"
	qPacker  = "aaaaaaaa-0000-0000-0000-000000000007"
	qNewRep  = "aaaaaaaa-0000-0000-0000-000000000008"
	qProduct = "bbbbbbbb-0000-0000-0000-000000000001"
)

type fakeBoard struct {
	data query.BoardData
	req  query.BoardRequest
	// set are the members with a target for the month SetMembers is asked about
	set   map[string]bool
	asked []string
	trail []query.HistoryRow
}

func (f *fakeBoard) Board(_ context.Context, _ tenancy.ID, req query.BoardRequest) (query.BoardData, error) {
	f.req = req
	return f.data, nil
}
func (f *fakeBoard) History(context.Context, tenancy.ID, string, string) ([]query.HistoryRow, error) {
	return f.trail, nil
}
func (f *fakeBoard) SetMembers(_ context.Context, _ tenancy.ID, _ string, members []string) (map[string]bool, error) {
	f.asked = members
	out := map[string]bool{}
	for _, m := range members {
		if f.set[m] {
			out[m] = true
		}
	}
	return out, nil
}

// people is the company; sellers who among them sells.
type people struct {
	all     []targetplan.Member
	sellers map[string]bool
}

func (p people) Members(_ context.Context, _ tenancy.ID, ids []string, all bool) ([]targetplan.Member, error) {
	var out []targetplan.Member
	for _, m := range p.all {
		if all || slices.Contains(ids, m.MembershipID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (p people) Sellers(_ context.Context, _ tenancy.ID, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		if p.sellers[id] {
			out[id] = true
		}
	}
	return out, nil
}

type names struct{}

func (names) ProductNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{qProduct: "Azee 250"}, nil
}
func (names) ActiveProducts(context.Context, tenancy.ID, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

type policyOf string

func (p policyOf) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	v.Policy.Targets.Basis = string(p)
	return v, nil
}

func paise(v int64) *int64 { return &v }

// company: the owner; the manager under them with two reps, a leaver with a target, a leaver
// with nothing, a packer who sells nothing, and a new rep (sells, no plan yet).
func company() people {
	return people{
		all: []targetplan.Member{
			{MembershipID: qOwner, Name: "Owner", Active: true, Rank: 0},
			{MembershipID: qManager, Name: "Manager", Active: true, ReportsTo: qOwner, Rank: 20},
			{MembershipID: qRepB, Name: "Bina", Active: true, ReportsTo: qManager, Rank: 50},
			{MembershipID: qRepA, Name: "Asha", Active: true, ReportsTo: qManager, Rank: 50},
			{MembershipID: qLeaver, Name: "Leaver", Active: false, ReportsTo: qManager, Rank: 50},
			{MembershipID: qIdle, Name: "Gone", Active: false, ReportsTo: qManager, Rank: 50},
			{MembershipID: qPacker, Name: "Packer", Active: true, ReportsTo: qOwner, Rank: 50},
			{MembershipID: qNewRep, Name: "Neha", Active: true, ReportsTo: qManager, Rank: 50},
		},
		sellers: map[string]bool{qManager: true, qRepA: true, qRepB: true, qNewRep: true, qLeaver: true},
	}
}

// tree answers company()'s reporting tree.
type tree struct{}

func (tree) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	byID := map[string]targetplan.Member{}
	for _, m := range company().all {
		byID[m.MembershipID] = m
	}
	out := []hierarchy.Node{{ID: id, Left: !byID[id].Active}}
	for _, m := range byID {
		for boss := m.ReportsTo; boss != ""; boss = byID[boss].ReportsTo {
			if boss == id {
				out = append(out, hierarchy.Node{ID: m.MembershipID, Left: !m.Active})
				break
			}
		}
	}
	return out, nil
}

func reach(t *testing.T, in leadscope.ReachInput) leadscope.Reach {
	t.Helper()
	nodes, err := tree{}.Subtree(t.Context(), "t", in.TeamRoot())
	if err != nil {
		t.Fatal(err)
	}
	r := leadscope.ResolveReach(in, nodes)
	return r
}

func TestGetTargets_RollsUpTheTreeOfThePeopleWhoSell(t *testing.T) {
	t.Parallel()
	board := &fakeBoard{data: query.BoardData{
		Plans: []query.PlanRow{
			{MembershipID: qRepA, Period: "2026-11", ValuePaise: paise(650000), Version: 2},
			{MembershipID: qRepB, Period: "2026-11", ValuePaise: paise(300000), Version: 1},
			{MembershipID: qLeaver, Period: "2026-11", ValuePaise: paise(100000), Version: 1},
		},
		Lines:    []query.PlanLineRow{{MembershipID: qRepA, Period: "2026-11", ProductID: qProduct, Quantity: 100}},
		Achieved: map[string]int64{qRepA: 510000, qRepB: 120000, qLeaver: 40000},
		Products: []query.MemberProductQty{{MembershipID: qRepA, ProductID: qProduct, Quantity: 60}},
	}}
	// 2026-11-24 22:00 UTC is already the 25th in the company's day (+05:30)
	h := query.NewGetTargetsHandler(board, company(), names{}, policyOf("billed"), func() time.Time { return time.Date(2026, 11, 24, 22, 0, 0, 0, time.UTC) })

	view, err := h.Handle(t.Context(), query.GetTargetsQuery{
		TenantID: qTenant, CallerID: qOwner, Scope: leadscope.All(), Reach: reach(t, leadscope.ReachInput{MembershipID: qOwner, Company: true, Rank: 0}),
		From: "2026-11", To: "2026-11",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Basis != "billed" || !board.req.All || view.CurrentPeriod != "2026-11" || view.CurrentDay != 25 {
		t.Fatalf("basis %q all %v current %s day %d", view.Basis, board.req.All, view.CurrentPeriod, view.CurrentDay)
	}
	var order []string
	byID := map[string]query.TargetNodeView{}
	for _, n := range view.Nodes {
		order = append(order, n.Name)
		byID[n.MembershipID] = n
	}
	// owner, manager, then the reports by name; the idle leaver and the packer (no sales, no
	// target, nobody under them who sells) are left out, the new rep who sells stays
	if want := []string{"Owner", "Manager", "Asha", "Bina", "Leaver", "Neha"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if m := byID[qManager]; m.TeamTargetPaise == nil || *m.TeamTargetPaise != 1050000 || m.TeamAchievedPaise != 670000 || m.TargetPaise != nil {
		t.Errorf("manager roll-up = %+v", m)
	}
	if o := byID[qOwner]; o.TeamTargetPaise == nil || *o.TeamTargetPaise != 1050000 || o.Depth != 0 || o.CanSet {
		t.Errorf("owner roll-up = %+v (never settable by themself)", o)
	}
	a := byID[qRepA]
	if a.Depth != 2 || a.Version != 2 || len(a.Products) != 1 || a.Products[0].Name != "Azee 250" || a.Products[0].SoldQty != 60 || a.Products[0].TargetQty != 100 {
		t.Errorf("asha = %+v", a)
	}
	for _, id := range []string{qManager, qRepA, qRepB, qLeaver, qNewRep} {
		if !byID[id].CanSet {
			t.Errorf("%s: the owner sets it", byID[id].Name)
		}
	}
}

// Review TGR-I1: a member who reads every order (read_all) but sets targets for their team only
// sees can_set on their subtree.
func TestGetTargets_CanSetFollowsTheReachNotTheReadScope(t *testing.T) {
	t.Parallel()
	board := &fakeBoard{data: query.BoardData{Achieved: map[string]int64{}}}
	h := query.NewGetTargetsHandler(board, company(), names{}, policyOf("billed"), time.Now)
	view, err := h.Handle(t.Context(), query.GetTargetsQuery{
		TenantID: qTenant, CallerID: qRepA, Scope: leadscope.All(), Reach: reach(t, leadscope.ReachInput{MembershipID: qRepA, Team: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range view.Nodes {
		if n.CanSet {
			t.Errorf("%s is not under the caller: %+v", n.Name, n)
		}
	}
}

func TestGetTargets_RepSeesOnlyTheirScope_AndNoRangeIsThisMonth(t *testing.T) {
	t.Parallel()
	board := &fakeBoard{data: query.BoardData{Achieved: map[string]int64{}}}
	h := query.NewGetTargetsHandler(board, company(), names{}, policyOf("booked"), func() time.Time { return time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC) })
	scope := leadscope.Resolve(leadscope.Input{MembershipID: qRepA}, nil)
	view, err := h.Handle(t.Context(), query.GetTargetsQuery{TenantID: qTenant, CallerID: qRepA, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if board.req.All || len(board.req.Members) != 1 || board.req.Members[0] != qRepA || board.req.Basis != "booked" {
		t.Errorf("request = %+v", board.req)
	}
	// 19:00 UTC on the 30th is 00:30 on 1 December in the company's day: its month, not the server's
	if len(view.Nodes) != 1 || view.From != "2026-12" || view.To != "2026-12" || view.CurrentPeriod != "2026-12" || view.CurrentDay != 1 {
		t.Errorf("view = %+v", view)
	}
}

func TestGetTargetHistory_OutsideTheScopeIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetTargetHistoryHandler(&fakeBoard{trail: []query.HistoryRow{{}}}, company(), names{})
	q := query.GetTargetHistoryQuery{TenantID: qTenant, Member: qRepA, Period: "2026-11"}
	_, err := h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrTargetHistoryNotFound, "a trail exists, the caller's scope does not reach it")
	q.Scope = leadscope.All()
	_, err = h.Handle(t.Context(), q)
	require.NoError(t, err)
}

func TestParsePeriodRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"2026-10", "2026-12", true}, {"2026-11", "2026-11", true}, {"2026-04", "2027-03", true}, {"", "", true},
		{"2026-12", "2026-10", false}, {"2026-01", "2027-01", false}, {"2026-1", "2026-12", false}, {"2026-11", "", false},
	} {
		h := query.NewGetTargetsHandler(&fakeBoard{data: query.BoardData{Achieved: map[string]int64{}}}, people{}, names{}, policyOf("billed"), time.Now)
		_, err := h.Handle(t.Context(), query.GetTargetsQuery{TenantID: qTenant, CallerID: qOwner, Scope: leadscope.All(), From: tc.from, To: tc.to})
		if (err == nil) != tc.ok {
			t.Errorf("%s..%s: err = %v", tc.from, tc.to, err)
		}
	}
}

// Review TGR-I4: the count is exact over the people the grid offers: active members the caller
// reaches who sell, less those with a target for the month (a value or product lines), never the
// caller, never a packer, never a leaver; the whole company's count is the same rule.
func TestCountTargetsToSet(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     leadscope.ReachInput
		set    map[string]bool
		want   int64
		asked  []string
		noRead bool
	}{
		{"the owner: every active seller below them without one", leadscope.ReachInput{MembershipID: qOwner, Company: true, Rank: 0},
			map[string]bool{qRepA: true}, 3, []string{qManager, qRepB, qNewRep, qRepA}, false},
		{"the owner, everyone set: nothing to do", leadscope.ReachInput{MembershipID: qOwner, Company: true, Rank: 0},
			map[string]bool{qRepA: true, qRepB: true, qManager: true, qNewRep: true}, 0, nil, false},
		{"the manager: their reps, never themself", leadscope.ReachInput{MembershipID: qManager, Team: true},
			map[string]bool{qRepA: true}, 2, []string{qRepB, qNewRep, qRepA}, false},
		{"a company-wide setter below the manager's rank skips the manager", leadscope.ReachInput{MembershipID: qRepA, Company: true, Rank: 30},
			map[string]bool{}, 2, []string{qRepB, qNewRep}, false},
		{"a reach that covers nobody reads nothing", leadscope.ReachInput{MembershipID: qRepA}, nil, 0, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &fakeBoard{set: tc.set}
			n, err := query.NewCountTargetsToSetHandler(board, company()).Handle(t.Context(), query.CountTargetsToSetQuery{
				TenantID: qTenant, Reach: reach(t, tc.in), Period: "2026-12",
			})
			if err != nil {
				t.Fatal(err)
			}
			if n != tc.want {
				t.Errorf("count = %d, want %d", n, tc.want)
			}
			if tc.noRead && board.asked != nil {
				t.Errorf("read the plans of %v", board.asked)
			}
			if tc.asked != nil {
				got, want := slices.Sorted(slices.Values(board.asked)), slices.Sorted(slices.Values(tc.asked))
				if !slices.Equal(got, want) {
					t.Errorf("asked about %v, want %v", got, want)
				}
			}
		})
	}
}
