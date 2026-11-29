package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

const (
	qOwner   = "aaaaaaaa-0000-0000-0000-000000000001"
	qManager = "aaaaaaaa-0000-0000-0000-000000000002"
	qRepA    = "aaaaaaaa-0000-0000-0000-000000000003"
	qRepB    = "aaaaaaaa-0000-0000-0000-000000000004"
	qLeaver  = "aaaaaaaa-0000-0000-0000-000000000005"
	qIdle    = "aaaaaaaa-0000-0000-0000-000000000006"
	qProduct = "bbbbbbbb-0000-0000-0000-000000000001"
)

type fakeBoard struct {
	data query.BoardData
	req  query.BoardRequest
}

func (f *fakeBoard) Board(_ context.Context, _ tenancy.ID, req query.BoardRequest) (query.BoardData, error) {
	f.req = req
	return f.data, nil
}
func (*fakeBoard) History(context.Context, tenancy.ID, string, string) ([]query.HistoryRow, error) {
	return []query.HistoryRow{}, nil
}
func (*fakeBoard) Goals(context.Context, tenancy.ID, string, []string, bool) (map[string]int64, error) {
	return map[string]int64{}, nil
}

type people []targetplan.Member

func (p people) Members(context.Context, tenant.ID, []string, bool) ([]targetplan.Member, error) {
	return p, nil
}

type names struct{}

func (names) ProductNames(context.Context, tenant.ID, []string) (map[string]string, error) {
	return map[string]string{qProduct: "Azee 250"}, nil
}
func (names) ActiveProducts(context.Context, tenant.ID, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

type policyOf string

func (p policyOf) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	v.Policy.Targets.Basis = string(p)
	return v, nil
}

func paise(v int64) *int64 { return &v }

func TestGetTargets_RollsUpTheTreeAndNamesProducts(t *testing.T) {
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
	h := query.NewGetTargetsHandler(board, people{
		{MembershipID: qOwner, Name: "Owner", Active: true},
		{MembershipID: qManager, Name: "Manager", Active: true, ReportsTo: qOwner},
		{MembershipID: qRepB, Name: "Bina", Active: true, ReportsTo: qManager},
		{MembershipID: qRepA, Name: "Asha", Active: true, ReportsTo: qManager},
		{MembershipID: qLeaver, Name: "Leaver", Active: false, ReportsTo: qManager},
		{MembershipID: qIdle, Name: "Gone", Active: false, ReportsTo: qManager},
	}, names{}, policyOf("billed"), func() time.Time { return time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC) })

	view, err := h.Handle(t.Context(), query.GetTargetsQuery{
		TenantID: "11111111-1111-1111-1111-111111111111", CallerID: qOwner, Scope: leadscope.All(), From: "2026-11", To: "2026-11",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Basis != "billed" || !board.req.All {
		t.Fatalf("basis %q all %v", view.Basis, board.req.All)
	}
	var order []string
	byID := map[string]query.TargetNodeView{}
	for _, n := range view.Nodes {
		order = append(order, n.Name)
		byID[n.MembershipID] = n
	}
	// owner, manager, then the reports by name; the idle leaver (no target, nothing achieved) is dropped
	want := []string{"Owner", "Manager", "Asha", "Bina", "Leaver"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
	if m := byID[qManager]; m.TeamTargetPaise == nil || *m.TeamTargetPaise != 1050000 || m.TeamAchievedPaise != 670000 || m.TargetPaise != nil {
		t.Errorf("manager roll-up = %+v", m)
	}
	if o := byID[qOwner]; o.TeamTargetPaise == nil || *o.TeamTargetPaise != 1050000 || o.Depth != 0 {
		t.Errorf("owner roll-up = %+v", o)
	}
	a := byID[qRepA]
	if a.Depth != 2 || a.Version != 2 || len(a.Products) != 1 || a.Products[0].Name != "Azee 250" || a.Products[0].SoldQty != 60 || a.Products[0].TargetQty != 100 {
		t.Errorf("asha = %+v", a)
	}
}

func TestGetTargets_RepSeesOnlyTheirScope(t *testing.T) {
	t.Parallel()
	board := &fakeBoard{data: query.BoardData{Achieved: map[string]int64{}}}
	h := query.NewGetTargetsHandler(board, people{{MembershipID: qRepA, Name: "Asha", Active: true}}, names{}, policyOf("booked"), nil)
	scope, err := leadscope.Resolve(t.Context(), nil, "t", leadscope.Input{MembershipID: qRepA})
	if err != nil {
		t.Fatal(err)
	}
	view, err := h.Handle(t.Context(), query.GetTargetsQuery{TenantID: "11111111-1111-1111-1111-111111111111", CallerID: qRepA, Scope: scope, From: "2026-11", To: "2026-11"})
	if err != nil {
		t.Fatal(err)
	}
	if board.req.All || len(board.req.Members) != 1 || board.req.Members[0] != qRepA || board.req.Basis != "booked" {
		t.Errorf("request = %+v", board.req)
	}
	if len(view.Nodes) != 1 {
		t.Errorf("nodes = %d", len(view.Nodes))
	}
}

func TestParsePeriodRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"2026-10", "2026-12", true}, {"2026-11", "2026-11", true}, {"2026-04", "2027-03", true},
		{"2026-12", "2026-10", false}, {"2026-01", "2027-01", false}, {"2026-1", "2026-12", false}, {"", "", false},
	} {
		h := query.NewGetTargetsHandler(&fakeBoard{data: query.BoardData{Achieved: map[string]int64{}}}, people{}, names{}, policyOf("billed"), nil)
		_, err := h.Handle(t.Context(), query.GetTargetsQuery{
			TenantID: "11111111-1111-1111-1111-111111111111", CallerID: qOwner, Scope: leadscope.All(), From: tc.from, To: tc.to,
		})
		if (err == nil) != tc.ok {
			t.Errorf("%s..%s: err = %v", tc.from, tc.to, err)
		}
	}
}
