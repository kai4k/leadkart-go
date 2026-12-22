//go:build integration

// arch-test:raw-sql-reason — the distribution walk counts the pick log and the reminders of a lead: no route lists them.
// arch-test:no-timeout-needed — newPlatformE2E → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; per-request
// HTTP uses t.Context().
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

// Distribution rules end-to-end (marketplace 2.11, design call 23): the company's rules route a new lead with no assignee and a
// first-call reminder follows the assignment, over the real mux, Postgres and the worker's subscribers.

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

const distributionRulesURL = "/api/v1/crm/distribution-rules"

// newDistributionHandlers are the worker's three distribution subscribers on pool, as wireCrm registers them.
func newDistributionHandlers(pool *pgxpool.Pool) []cqrs.EventHandler {
	tx := pg.NewTransactor(pool)
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	rules := crmadapters.NewDistributionRepository(pool, tx)
	reminders := crmadapters.NewReminderRepository(pool, tx)
	assign := crmcommand.NewAssignLeadHandler(leads, crmadapters.NewAssignmentHistoryRepository(pool, tx), reminders, tx, newProductionHierarchyReader(tx), time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	create := crmcommand.NewCreateReminderHandler(leads, reminders, tx, time.Now, func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) })
	return crmsubscribers.DistributionHandlers(
		crmsubscribers.NewRouteRegisteredLeadsSubscriber(crmcommand.NewRouteLeadHandler(tx, rules, rules, rules, rules, crmadapters.NewOutboxEnqueuer(), time.Now)),
		crmsubscribers.NewAssignRoutedLeadSubscriber(crmcommand.NewAssignRoutedLeadHandler(assign, rules)),
		crmsubscribers.NewFirstCallReminderSubscriber(crmcommand.NewCreateFirstCallReminderHandler(rules, rules, rules, create, crmcommand.FirstCallReminderID)))
}

// distributionBuyer is a company whose buyer may buy, read the CRM and write the distribution rules, with one colleague to route to.
func (f platformE2E) distributionBuyer(t *testing.T, slug string) (b registeredTenant, rep, other createdMember) {
	t.Helper()
	b = f.id.registerAndLogin(t, slug)
	rep, other = f.id.createMember(t, b, "rep"), f.id.createMember(t, b, "other")
	p := permission.IdentityPermissions
	b.AccessToken = f.mintBuyerTokenWith(t, b, p.Marketplace.Leads.Browse, p.Marketplace.Leads.Purchase, p.Marketplace.Wallet.Read, p.Marketplace.Purchases.Read,
		p.Crm.Leads.Read, p.Crm.Leads.Manage, p.Crm.Leads.Assign, p.Crm.Leads.ReadAll, p.Crm.DistributionRules.Manage)
	f.seedAllowance(t, b.TenantID, 5)
	return b, rep, other
}

func (f platformE2E) putRules(t *testing.T, b registeredTenant, body crmports.SetDistributionRulesRequest, hdr map[string]string) httpResp {
	t.Helper()
	return f.id.doWithHeaders(t, http.MethodPut, distributionRulesURL, b.AccessToken, body, hdr)
}

func oneRule(members ...string) []crmports.DistributionRuleDto {
	return []crmports.DistributionRuleDto{{Kind: "round_robin", Members: members, PincodePrefixes: []string{}, Districts: []string{}, States: []string{}}}
}

func (f platformE2E) crmLead(t *testing.T, b registeredTenant, purchaseID string) (assignee string, ok bool) {
	t.Helper()
	l, err := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool)).GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), purchaseID)
	if err != nil {
		return "", false
	}
	return l.AssigneeMembershipID(), true
}

func (f platformE2E) count(t *testing.T, b registeredTenant, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), b.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, query, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// firstCalls is how many pending first-call reminders the member holds.
func (f platformE2E) firstCalls(t *testing.T, b registeredTenant, membershipID string) (n int) {
	t.Helper()
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), b.TenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
		n, err = crmtest.PendingRemindersOfType(ctx, tx, tenant.ID(b.TenantID), membershipID, "first_call")
		return err
	}); err != nil {
		t.Fatalf("first-call reminders: %v", err)
	}
	return n
}

// A bought lead nobody was named for is given by the rules to the member they pick, and the first-call reminder follows.
func TestE2E_Distribution_PurchasedLeadIsRouted(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	b, rep, _ := f.distributionBuyer(t, "routebuyer")
	hours := 24
	if r := f.putRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID), FirstCallHours: &hours, Reason: "the rep takes everything"}, nil); r.status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.status, r.body)
	}

	id := createdID(t, f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.verifiedLead(t, op, "Routed Pharma")}))
	f.waitPurchase(t, b, id, "confirmed")
	waitFor(t, "the rules to give the bought lead to the rep", func() bool {
		a, ok := f.crmLead(t, b, id)
		return ok && a == rep.membershipID
	})
	if n := f.firstCalls(t, b, rep.membershipID); n != 1 {
		waitFor(t, "the first-call reminder", func() bool {
			return f.firstCalls(t, b, rep.membershipID) == 1
		})
	}
}

// A lead bought with a colleague named is not the rules' to route: it stays with them, and no pick is recorded for it.
func TestE2E_Distribution_AssignedOnPurchaseIsNotRouted(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	b, rep, other := f.distributionBuyer(t, "namedbuyer")
	if r := f.putRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID), Reason: "the rep takes everything"}, nil); r.status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.status, r.body)
	}
	named := createdID(t, f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.verifiedLead(t, op, "Named Pharma"), AssignToMembershipID: other.membershipID}))
	f.waitPurchase(t, b, named, "confirmed")
	// a second lead, bought with nobody named, is routed: the router is running, so the first was left alone on purpose
	free := createdID(t, f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.verifiedLead(t, op, "Free Pharma")}))
	f.waitPurchase(t, b, free, "confirmed")
	waitFor(t, "the second lead to be routed", func() bool {
		a, ok := f.crmLead(t, b, free)
		return ok && a == rep.membershipID
	})
	if a, ok := f.crmLead(t, b, named); !ok || a != other.membershipID {
		t.Fatalf("the named lead is with %q (found %v), want the colleague %s", a, ok, other.membershipID)
	}
	if n := f.count(t, b, `SELECT count(*) FROM crm.distribution_picks`); n != 1 {
		t.Errorf("%d picks recorded, want 1 (only the lead nobody was named for)", n)
	}
}

// A customer a workbook import lands with no owner is routed like any new lead.
func TestE2E_Distribution_ImportedCustomersAreRouted(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	rep := r.f.createMember(t, r.owner, "rep")
	if res := r.f.doWithHeaders(t, http.MethodPut, distributionRulesURL, r.owner.AccessToken,
		crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID), Reason: "the rep takes everything"}, nil); res.status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", res.status, res.body)
	}
	_, landed := r.importCustomers(t, crmcommand.ImportCustomerRow{Key: "D1", Name: "Routed Medicals", Phone: "9829033333"})
	if len(landed) != 1 || landed[0].ID == "" || landed[0].AssigneeMembershipID != "" {
		t.Fatalf("landed = %+v, want one landed customer with no owner", landed)
	}
	waitFor(t, "the rules to give the imported customer to the rep", func() bool {
		return r.lead(t, landed[0].ID).AssigneeMembershipID == rep.membershipID
	})
}

// The same X-Command-Id replays the stored answer: the rules are written once, at version 1; a new command is version 2.
func TestE2E_Distribution_PutReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	b, rep, other := f.distributionBuyer(t, "putreplay")
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-0000000d1570"}
	body := crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID), Reason: "first"}
	first := f.putRules(t, b, body, hdr)
	second := f.putRules(t, b, body, hdr)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("first %d %s, replay %d %s (replay header %q): want the same answer twice", first.status, first.body, second.status, second.body, second.header.Get("X-Idempotent-Replay"))
	}
	if got := decodeInto[crmports.DistributionRulesDto](t, first.body); got.Version != 1 || len(got.Rules) != 1 {
		t.Fatalf("answer = %+v, want version 1 with one rule", got)
	}
	third := f.putRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID, other.membershipID), Reason: "second"}, nil)
	if got := decodeInto[crmports.DistributionRulesDto](t, third.body); third.status != http.StatusOK || got.Version != 2 || len(got.Rules[0].Members) != 2 {
		t.Fatalf("a new command: %d %s, want version 2", third.status, third.body)
	}
	read := f.id.authedJSON(t, http.MethodGet, distributionRulesURL, b.AccessToken, nil)
	if got := decodeInto[crmports.DistributionRulesDto](t, read.body); read.status != http.StatusOK || got.Version != 2 {
		t.Fatalf("GET: %d %s, want version 2", read.status, read.body)
	}
	// a member who is not the company's is a field refusal, and nothing changes
	bad := f.putRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule("00000000-0000-7000-8000-000000000001"), Reason: "x"}, nil)
	if bad.status != http.StatusUnprocessableEntity {
		t.Fatalf("a stranger as a member: %d %s, want 422", bad.status, bad.body)
	}
}

// The first-call reminder follows any first assignment of a new lead, a lead bought with a colleague named included: it is created
// assigned, so no routing and no crm.lead_assigned.v1 stand between the purchase and the SLA.
func TestE2E_Distribution_AssignedOnPurchaseGetsTheFirstCallReminder(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	b, rep, other := f.distributionBuyer(t, "namedcall")
	hours := 12
	if r := f.putRules(t, b, crmports.SetDistributionRulesRequest{Rules: oneRule(rep.membershipID), FirstCallHours: &hours, Reason: "call within the half day"}, nil); r.status != http.StatusOK {
		t.Fatalf("put the rules: %d %s", r.status, r.body)
	}
	named := createdID(t, f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: f.verifiedLead(t, op, "Named Call Pharma"), AssignToMembershipID: other.membershipID}))
	f.waitPurchase(t, b, named, "confirmed")
	waitFor(t, "the named colleague's first-call reminder", func() bool {
		return f.firstCalls(t, b, other.membershipID) == 1
	})
}
