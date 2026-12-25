package approval_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// Ranks as the token carries them: Owner 0, Administrator 10, Senior Manager 15, Manager 20,
// Team Lead 30, a rep 50.
const (
	rep, lead, manager, senior, admin, owner = memberid.ID("rep"), memberid.ID("lead"), memberid.ID("manager"), memberid.ID("senior"), memberid.ID("admin"), memberid.ID("owner")
)

func requestBy(t *testing.T, by memberid.ID) *approval.Request {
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

func cand(id memberid.ID, rank int) approval.Candidate {
	return approval.Candidate{MembershipID: id, Rank: rank}
}

func allow(approval.Kind) bool { return true }

// A decider is above a requester only when the requester is in their subtree; the Administrator
// tier is above everyone; nobody is above their own request.
func TestDecisionFacts_DeciderInSubtreeOnly(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	thirty, ten := 30, 10
	leadCaller := approval.Caller{MembershipID: lead, Rank: &thirty, MayApprove: allow}

	f := approval.NewDecisionFacts(p, leadCaller, []memberid.ID{rep})
	if f.Decider(requestBy(t, lead)).Above {
		t.Error("nobody is above their own request")
	}
	if !f.Decider(requestBy(t, rep)).Above || f.Decider(requestBy(t, "stranger")).Above {
		t.Error("the lead is above the rep, and above nobody else")
	}

	f = approval.NewDecisionFacts(p, approval.Caller{MembershipID: admin, Rank: &ten, MayApprove: allow}, nil)
	if !f.Decider(requestBy(t, "stranger")).Above {
		t.Error("the administrator tier is above everyone")
	}
}

// The tree is read only when a request in hand is someone else's and the caller is not above all.
func TestSubtreeNeeded_OnlyForSomeoneElsesRequests(t *testing.T) {
	t.Parallel()
	thirty, ten := 30, 10
	leadCaller := approval.Caller{MembershipID: lead, Rank: &thirty}
	if approval.SubtreeNeeded(leadCaller, requestBy(t, lead), requestBy(t, lead)) || approval.SubtreeNeeded(leadCaller) {
		t.Error("the caller's own requests (or none) need no walk")
	}
	if !approval.SubtreeNeeded(leadCaller, requestBy(t, lead), requestBy(t, rep)) {
		t.Error("a rep's request in hand needs the walk")
	}
	if approval.SubtreeNeeded(approval.Caller{MembershipID: admin, Rank: &ten}, requestBy(t, rep)) {
		t.Error("the administrator tier needs no walk")
	}
}

func TestBelow_ExcludesTheCaller(t *testing.T) {
	t.Parallel()
	got := approval.Below(lead, []string{"lead", "rep"})
	if len(got) != 1 || got[0] != rep {
		t.Errorf("Below = %v, want [rep]", got)
	}
}

// DecideBox: pending requests below the caller, within their limit; nothing without the permission,
// under impersonation or without a rank.
func TestDecideBox_NeedsPermissionRankAndNoImpersonation(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	thirty := 30
	f := approval.NewDecisionFacts(p, approval.Caller{MembershipID: lead, Rank: &thirty, MayApprove: allow}, []memberid.ID{rep})
	box, ok := f.DecideBox(approval.KindDiscount)
	if !ok || box.CallerRank != 30 || len(box.Requesters) != 1 || box.MaxValue == nil || *box.MaxValue != 800 {
		t.Errorf("DecideBox = %+v, %v", box, ok)
	}
	for name, c := range map[string]approval.Caller{
		"no permission": {MembershipID: lead, Rank: &thirty},
		"impersonating": {MembershipID: lead, Rank: &thirty, MayApprove: allow, Impersonating: true},
		"no rank":       {MembershipID: lead, MayApprove: allow},
	} {
		if _, ok := approval.NewDecisionFacts(p, c, nil).DecideBox(approval.KindDiscount); ok {
			t.Errorf("%s: DecideBox ok, want none", name)
		}
	}
}

// The notification of a new request goes to the NEAREST member above the requester who may decide
// it: active holder (the caller narrows the chain to those), strictly senior, limit covering the
// value; else the Administrator tier, an Administrator before the Owner; else nobody.
func TestNearestApprover_ChainBeforeAdmins(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default() // discount tiers 5/8/12/15 %, write-off 0/0/₹500/₹2,000; cap 100 %
	chain := []approval.Candidate{cand(lead, 30), cand(manager, 20), cand(senior, 15)}
	admins := []approval.Candidate{cand(owner, 0), cand(admin, 10)}
	for name, tc := range map[string]struct {
		kind   approval.Kind
		value  int64
		chain  []approval.Candidate
		admins []approval.Candidate
		want   memberid.ID
	}{
		"8% is the lead's":                         {approval.KindDiscount, 800, chain, admins, lead},
		"10% passes the lead to the manager":       {approval.KindDiscount, 1000, chain, admins, manager},
		"14% goes to the senior manager":           {approval.KindDiscount, 1400, chain, admins, senior},
		"30% leaves the chain for the admin tier":  {approval.KindDiscount, 3000, chain, admins, admin},
		"₹400 written off: the manager (₹500)":     {approval.KindWriteOff, 40000, chain, admins, manager},
		"₹1,500 written off: the senior manager":   {approval.KindWriteOff, 150000, chain, admins, senior},
		"no chain: an administrator first":         {approval.KindDiscount, 800, nil, admins, admin},
		"no administrator: the owner":              {approval.KindDiscount, 800, nil, []approval.Candidate{cand(owner, 0)}, owner},
		"a non-admin in the admin list is ignored": {approval.KindDiscount, 800, nil, []approval.Candidate{cand(manager, 20)}, ""},
		"nobody at all":                            {approval.KindWriteOff, 40000, nil, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := approval.NearestApprover(p, tc.kind, tc.value, rep, 50, tc.chain, tc.admins)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("NearestApprover = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

// Strictly senior, never the requester: a chain of peers and juniors skips to whoever is above.
func TestNearestApprover_StrictlySeniorAndNeverTheRequester(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	got, ok := approval.NearestApprover(p, approval.KindDiscount, 900, lead, 30,
		[]approval.Candidate{cand(lead, 30), cand("peer", 30), cand(rep, 50), cand(manager, 20)}, nil)
	if !ok || got != manager {
		t.Errorf("a lead's request = %q, %v; want the manager above (peers, juniors and the requester skipped)", got, ok)
	}
}

// Limit is the caller's own limit: bps for a discount, paise for a write-off, nil for none.
func TestLimit_FollowsTheTier(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	thirty, zero := 30, 0
	if l := approval.Limit(p, approval.Caller{Rank: &thirty}, approval.KindDiscount); l == nil || *l != 800 {
		t.Errorf("a lead's discount limit = %v, want 800 bps", l)
	}
	if l := approval.Limit(p, approval.Caller{Rank: &thirty}, approval.KindWriteOff); l == nil || *l != 0 {
		t.Errorf("a lead's write-off limit = %v, want 0", l)
	}
	if l := approval.Limit(p, approval.Caller{Rank: &zero}, approval.KindWriteOff); l != nil {
		t.Errorf("the owner's write-off limit = %v, want none", *l)
	}
}

// Covers follows the tier limits: a discount up to the tier (the cap for the admin tier), a
// write-off up to the tier and without limit for the admin tier.
func TestCovers_FollowsTheTierLimits(t *testing.T) {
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
		if got := approval.Covers(p, tc.kind, tc.rank, tc.value); got != tc.want {
			t.Errorf("%s: Covers = %v, want %v", name, got, tc.want)
		}
	}
}

// A decide box holds other members' requests only: the tree is read unless the caller is above everyone.
func TestSubtreeNeededForBox_UnlessTheAdministratorTier(t *testing.T) {
	t.Parallel()
	thirty, ten := 30, 10
	if !approval.SubtreeNeededForBox(approval.Caller{MembershipID: lead, Rank: &thirty}) {
		t.Error("a lead's box is the requests of those below them")
	}
	if approval.SubtreeNeededForBox(approval.Caller{MembershipID: admin, Rank: &ten}) {
		t.Error("the administrator tier needs no walk")
	}
}

// The decider a request is judged against takes the caller's permission, impersonation and tier limit.
func TestDecisionFacts_DeciderCarriesTheCaller(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	thirty, twenty := 30, 20
	r := requestBy(t, rep) // 800 bps

	d := approval.NewDecisionFacts(p, approval.Caller{MembershipID: lead, Rank: &thirty, MayApprove: allow, Impersonating: true}, []memberid.ID{rep}).Decider(r)
	if !d.Permitted || !d.Impersonating || !d.LimitCovers || d.MembershipID != lead {
		t.Errorf("a lead's 8%% decider = %+v", d)
	}
	d = approval.NewDecisionFacts(p, approval.Caller{MembershipID: manager, Rank: &twenty}, nil).Decider(r)
	if d.Permitted || d.Impersonating {
		t.Errorf("no permission, no impersonation = %+v", d)
	}
}
