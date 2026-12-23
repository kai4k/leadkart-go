//go:build integration

// arch-test:no-timeout-needed — newPlatformHTTP → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; per-request
// HTTP uses t.Context().
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

// Distribution rules end-to-end (marketplace 2.11, design call 23): the company's rules route a new lead with no assignee and a
// first-call reminder follows the assignment, over the real mux, Postgres and the worker's subscribers.

package ports_test

import (
	"net/http"
	"testing"

	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

func oneRule(members ...string) []crmports.DistributionRuleDto {
	return []crmports.DistributionRuleDto{{Kind: "round_robin", Members: members, PincodePrefixes: []string{}, Districts: []string{}, States: []string{}}}
}

// A bought lead nobody was named for is given by the rules to the member they pick, and the first-call reminder follows.
func TestHTTP_Distribution_PurchasedLeadIsRouted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	b, rep, _ := f.DistributionBuyer(t, "routebuyer")
	hours := 24
	if r := f.PutRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID), FirstCallHours: &hours, Reason: "the rep takes everything"}, nil); r.Status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.Status, r.Body)
	}

	id := hosttest.CreatedID(t, f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.VerifiedLead(t, op, "Routed Pharma")}))
	f.WaitPurchase(t, b, id, "confirmed")
	hosttest.WaitFor(t, "the rules to give the bought lead to the rep", func() bool {
		a, ok := f.CrmLead(t, b, id)
		return ok && a == rep.MembershipID
	})
	hosttest.WaitFor(t, "the first-call reminder", func() bool {
		return f.FirstCalls(t, b, rep.MembershipID) == 1
	})
	// a late duplicate (redelivered assignment) would push it past one
	if n := f.FirstCalls(t, b, rep.MembershipID); n != 1 {
		t.Fatalf("%d first-call reminders after settling, want exactly 1", n)
	}
}

// A lead bought with a colleague named is not the rules' to route: it stays with them, and no pick is recorded for it.
func TestHTTP_Distribution_AssignedOnPurchaseIsNotRouted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	b, rep, other := f.DistributionBuyer(t, "namedbuyer")
	if r := f.PutRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID), Reason: "the rep takes everything"}, nil); r.Status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.Status, r.Body)
	}
	named := hosttest.CreatedID(t, f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.VerifiedLead(t, op, "Named Pharma"), AssignToMembershipID: other.MembershipID}))
	f.WaitPurchase(t, b, named, "confirmed")
	// a second lead, bought with nobody named, is routed: the router is running, so the first was left alone on purpose
	free := hosttest.CreatedID(t, f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.VerifiedLead(t, op, "Free Pharma")}))
	f.WaitPurchase(t, b, free, "confirmed")
	hosttest.WaitFor(t, "the second lead to be routed", func() bool {
		a, ok := f.CrmLead(t, b, free)
		return ok && a == rep.MembershipID
	})
	if a, ok := f.CrmLead(t, b, named); !ok || a != other.MembershipID {
		t.Fatalf("the named lead is with %q (found %v), want the colleague %s", a, ok, other.MembershipID)
	}
	if n := f.DistributionPicks(t, b); n != 1 {
		t.Errorf("%d picks recorded, want 1 (only the lead nobody was named for)", n)
	}
}

// A customer a workbook import lands with no owner is routed like any new lead.
func TestHTTP_Distribution_ImportedCustomersAreRouted(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	rep := r.F.CreateMember(t, r.Owner, "rep")
	if res := r.F.DoWithHeaders(t, http.MethodPut, hosttest.DistributionRulesURL, r.Owner.AccessToken,
		crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID), Reason: "the rep takes everything"}, nil); res.Status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", res.Status, res.Body)
	}
	_, landed := r.ImportCustomers(t, crmcommand.ImportCustomerRow{Key: "D1", Name: "Routed Medicals", Phone: "9829033333"})
	if len(landed) != 1 || landed[0].ID == "" || landed[0].AssigneeMembershipID != "" {
		t.Fatalf("landed = %+v, want one landed customer with no owner", landed)
	}
	hosttest.WaitFor(t, "the rules to give the imported customer to the rep", func() bool {
		return r.Lead(t, landed[0].ID).AssigneeMembershipID == rep.MembershipID
	})
}

// The same X-Command-Id replays the stored answer: the rules are written once, at version 1; a new command is version 2.
func TestHTTP_Distribution_PutReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b, rep, other := f.DistributionBuyer(t, "putreplay")
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-0000000d1570"}
	body := crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID), Reason: "first"}
	first := f.PutRules(t, b, body, hdr)
	second := f.PutRules(t, b, body, hdr)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("first %d %s, replay %d %s (replay header %q): want the same answer twice", first.Status, first.Body, second.Status, second.Body, second.Header.Get("X-Idempotent-Replay"))
	}
	if got := hosttest.DecodeInto[crmports.DistributionRulesDto](t, first.Body); got.Version != 1 || len(got.Rules) != 1 {
		t.Fatalf("answer = %+v, want version 1 with one rule", got)
	}
	third := f.PutRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID, other.MembershipID), Reason: "second"}, nil)
	if got := hosttest.DecodeInto[crmports.DistributionRulesDto](t, third.Body); third.Status != http.StatusOK || got.Version != 2 || len(got.Rules[0].Members) != 2 {
		t.Fatalf("a new command: %d %s, want version 2", third.Status, third.Body)
	}
	read := f.Id.AuthedJSON(t, http.MethodGet, hosttest.DistributionRulesURL, b.AccessToken, nil)
	if got := hosttest.DecodeInto[crmports.DistributionRulesDto](t, read.Body); read.Status != http.StatusOK || got.Version != 2 {
		t.Fatalf("GET: %d %s, want version 2", read.Status, read.Body)
	}
	// a member who is not the company's is a field refusal, and nothing changes
	bad := f.PutRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule("00000000-0000-7000-8000-000000000001"), Reason: "x"}, nil)
	if bad.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a stranger as a member: %d %s, want 422", bad.Status, bad.Body)
	}
}

// The first-call reminder follows any first assignment of a new lead, a lead bought with a colleague named included: it is created
// assigned, so no routing and no crm.lead_assigned.v1 stand between the purchase and the SLA.
func TestHTTP_Distribution_AssignedOnPurchaseGetsTheFirstCallReminder(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	b, rep, other := f.DistributionBuyer(t, "namedcall")
	hours := 12
	if r := f.PutRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.MembershipID), FirstCallHours: &hours, Reason: "call within the half day"}, nil); r.Status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.Status, r.Body)
	}
	named := hosttest.CreatedID(t, f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.VerifiedLead(t, op, "Named Call Pharma"), AssignToMembershipID: other.MembershipID}))
	f.WaitPurchase(t, b, named, "confirmed")
	hosttest.WaitFor(t, "the named colleague's first-call reminder", func() bool {
		return f.FirstCalls(t, b, other.MembershipID) == 1
	})
}
