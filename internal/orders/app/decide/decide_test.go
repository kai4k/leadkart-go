package decide_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// countingTeam is a reporting tree (the lead over the rep) that counts its walks.
type countingTeam struct{ walks *int }

func (c countingTeam) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	*c.walks++
	out := []hierarchy.Node{{ID: m, Active: true}}
	if m == lead.String() {
		out = append(out, hierarchy.Node{ID: rep.String(), Active: true, Depth: 1})
	}
	return out, nil
}

type defaultPolicy struct{}

func (defaultPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil
}

func request(t *testing.T, by membership.ID) *approval.Request {
	t.Helper()
	r, err := approval.New(approval.NewInput{
		ID: approval.ID("r-" + by.String()), TenantID: "t-1", Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-1", RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead-1"},
		RequestedValue: 800, LimitAtRequest: 500, Requester: by, RequesterRank: 50,
		Reason: "matching the distributor's rate", Now: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The subtree is read only when a request in hand is someone else's (APR-M6): the caller's own
// requests need no walk; the Administrator tier needs none; a lead's facts place the rep below them.
func TestFactsForRequests_WalksTheTreeOnlyWhenItMatters(t *testing.T) {
	t.Parallel()
	walks := 0
	d := decide.New(countingTeam{walks: &walks}, defaultPolicy{})
	allow := func(approval.Kind) bool { return true }
	thirty, ten := 30, 10
	leadCaller := decide.Caller{MembershipID: lead, Rank: &thirty, MayApprove: allow}

	f, err := d.FactsForRequests(t.Context(), "t-1", leadCaller, request(t, lead), request(t, lead))
	if err != nil || walks != 0 {
		t.Fatalf("the lead's own requests: walks=%d err=%v, want no walk", walks, err)
	}
	if f.Decider(request(t, lead)).Above {
		t.Error("nobody is above their own request")
	}

	f, err = d.FactsForRequests(t.Context(), "t-1", leadCaller, request(t, lead), request(t, rep))
	if err != nil || walks != 1 {
		t.Fatalf("a rep's request in hand: walks=%d err=%v, want one walk", walks, err)
	}
	if !f.Decider(request(t, rep)).Above || f.Decider(request(t, "stranger")).Above {
		t.Error("the lead is above the rep, and above nobody else")
	}

	f, err = d.FactsForRequests(t.Context(), "t-1", decide.Caller{MembershipID: admin, Rank: &ten, MayApprove: allow}, request(t, rep))
	if err != nil || walks != 1 || !f.Decider(request(t, "stranger")).Above {
		t.Fatalf("the administrator tier: walks=%d err=%v, want no walk and above everyone", walks, err)
	}
}

// Ranks as the token carries them: Owner 0, Administrator 10, Senior Manager 15, Manager 20,
// Team Lead 30, a rep 50.
const (
	rep, lead, manager, senior, admin, owner = membership.ID("rep"), membership.ID("lead"), membership.ID("manager"), membership.ID("senior"), membership.ID("admin"), membership.ID("owner")
)

func cand(id membership.ID, rank int) decide.Candidate {
	return decide.Candidate{MembershipID: id, Rank: rank}
}

// The notification of a new request goes to the NEAREST member above the requester who may decide
// it: active holder (the caller narrows the chain to those), strictly senior, limit covering the
// value; else the Administrator tier, an Administrator before the Owner; else nobody.
func TestNearestApprover(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default() // discount tiers 5/8/12/15 %, write-off 0/0/₹500/₹2,000; cap 100 %
	chain := []decide.Candidate{cand(lead, 30), cand(manager, 20), cand(senior, 15)}
	admins := []decide.Candidate{cand(owner, 0), cand(admin, 10)}
	for name, tc := range map[string]struct {
		kind   approval.Kind
		value  int64
		chain  []decide.Candidate
		admins []decide.Candidate
		want   membership.ID
	}{
		"8% is the lead's":                         {approval.KindDiscount, 800, chain, admins, lead},
		"10% passes the lead to the manager":       {approval.KindDiscount, 1000, chain, admins, manager},
		"14% goes to the senior manager":           {approval.KindDiscount, 1400, chain, admins, senior},
		"30% leaves the chain for the admin tier":  {approval.KindDiscount, 3000, chain, admins, admin},
		"₹400 written off: the manager (₹500)":     {approval.KindWriteOff, 40000, chain, admins, manager},
		"₹1,500 written off: the senior manager":   {approval.KindWriteOff, 150000, chain, admins, senior},
		"no chain: an administrator first":         {approval.KindDiscount, 800, nil, admins, admin},
		"no administrator: the owner":              {approval.KindDiscount, 800, nil, []decide.Candidate{cand(owner, 0)}, owner},
		"a non-admin in the admin list is ignored": {approval.KindDiscount, 800, nil, []decide.Candidate{cand(manager, 20)}, ""},
		"nobody at all":                            {approval.KindWriteOff, 40000, nil, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := decide.NearestApprover(p, tc.kind, tc.value, rep, 50, tc.chain, tc.admins)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("NearestApprover = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

// Strictly senior, never the requester: a chain of peers and juniors (a lead asking, a lead and a rep
// above them by a raw-SQL tree) skips to the administrators.
func TestNearestApprover_StrictlySeniorAndNeverTheRequester(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	got, ok := decide.NearestApprover(p, approval.KindDiscount, 900, lead, 30,
		[]decide.Candidate{cand(lead, 30), cand("peer", 30), cand(rep, 50), cand(manager, 20)}, nil)
	if !ok || got != manager {
		t.Errorf("a lead's request = %q, %v; want the manager above (peers, juniors and the requester skipped)", got, ok)
	}
}

// Covers follows the tier limits: a discount up to the tier (the cap for the admin tier), a
// write-off up to the tier and without limit for the admin tier.
func TestCovers(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	for name, tc := range map[string]struct {
		kind  approval.Kind
		rank  int
		value int64
		want  bool
	}{
		"a lead's 8%":               {approval.KindDiscount, 30, 800, true},
		"a lead's 8.01%":            {approval.KindDiscount, 30, 801, false},
		"an admin's 90%":            {approval.KindDiscount, 10, 9000, true},
		"a lead writes off nothing": {approval.KindWriteOff, 30, 1, false},
		"a manager's ₹500":          {approval.KindWriteOff, 20, 50000, true},
		"the owner's ₹1,00,000":     {approval.KindWriteOff, 0, 10000000, true},
	} {
		if got := decide.Covers(p, tc.kind, tc.rank, tc.value); got != tc.want {
			t.Errorf("%s: Covers = %v, want %v", name, got, tc.want)
		}
	}
}
