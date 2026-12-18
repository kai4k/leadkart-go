package ports_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

// team is a reporting tree of one fixed subtree; current names who has not left the company.
type team struct {
	under   []string
	current map[string]bool
}

func (t team) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	out := make([]hierarchy.Node, 0, len(t.under))
	for _, id := range t.under {
		out = append(out, hierarchy.Node{ID: id, Depth: 1})
	}
	return out, nil
}

func (t team) IsCurrentMember(_ context.Context, _ tenancy.ID, member string) (bool, error) {
	return t.current[member], nil
}

func buyAssigning(t *testing.T, perms []string, tm team, assignee string) (int, string) {
	t.Helper()
	return buyAssigningLead(t, perms, tm, assignee, true)
}

// buyAssigningLead is buyAssigning for a lead the company can see (visible) or one it cannot (unknown or unlisted).
func buyAssigningLead(t *testing.T, perms []string, tm team, assignee string, visible bool) (int, string) {
	t.Helper()
	code, body, _ := buyAssigningWith(t, perms, tm, assignee, visible)
	return code, body
}

// buyAssigningWith also answers the marketplace fake, to see what the purchase read of the lead.
func buyAssigningWith(t *testing.T, perms []string, tm team, assignee string, visible bool) (int, string, *platformtest.FakeMarketplace) {
	t.Helper()
	claims := tenantClaims(perms)
	a, _, _ := buildApp(t)
	a.LeadTeam, a.Members = tm, tm
	leadID := ids.NewV7().String()
	market := platformtest.NewFakeMarketplace()
	if visible {
		market.Details[platformlead.ID(leadID)] = query.MarketplaceLeadDetail{}
	}
	a.Queries.GetMarketplaceLead = query.NewGetMarketplaceLeadHandler(market)
	a.Queries.LeadVisible = query.NewLeadVisibleHandler(market)
	rec := doRequest(t, wireMux(t, claims, a), "POST", "/api/v1/marketplace/purchases",
		ports.RequestPurchaseBody{LeadID: leadID, AssignToMembershipID: assignee})
	return rec.Code, rec.Body.String(), market
}

// A lead the company may not see is 404 whatever the assignment says: the assign verdict (403, 422) is not a way to learn the lead exists (ADR 0075).
func TestPurchase_AnInvisibleLeadIsNotFoundBeforeTheAssignVerdict(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	rep, gone := ids.NewV7().String(), ids.NewV7().String()
	tm := team{under: []string{rep}, current: map[string]bool{rep: true}}
	code, body := buyAssigningLead(t, buyerPerms, tm, rep, false) // no assign permission
	require.Equal(t, http.StatusNotFound, code, body)
	code, body = buyAssigningLead(t, append([]string{crm.Assign, crm.Read, crm.ReadAll}, buyerPerms...), tm, gone, false) // a leaver
	require.Equal(t, http.StatusNotFound, code, body)
}

var buyerPerms = []string{permission.IdentityPermissions.Marketplace.Leads.Purchase}

// Naming a member to receive the lead is an assignment: it needs the CRM's assign permission, and says so before anything else.
func TestPurchase_AssignNeedsAssignPermission(t *testing.T) {
	t.Parallel()
	rep := ids.NewV7().String()
	code, body := buyAssigning(t, buyerPerms, team{under: []string{rep}, current: map[string]bool{rep: true}}, rep)
	require.Equal(t, http.StatusForbidden, code, body)
	require.Contains(t, body, "assign_not_allowed")
}

// An assignee outside the buyer's reach is refused before the account is asked (the company here has no account: had the
// request got past the check, the answer would be 409 paid_mode_unavailable).
func TestPurchase_AssigneeOutsideTeamRefused(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	perms := append([]string{crm.Assign, crm.Read, crm.ReadTeam}, buyerPerms...)
	mine, stranger := ids.NewV7().String(), ids.NewV7().String()
	code, body := buyAssigning(t, perms, team{under: []string{mine}, current: map[string]bool{mine: true, stranger: true}}, stranger)
	require.Equal(t, http.StatusUnprocessableEntity, code, body)
	require.Contains(t, body, "assignee_not_eligible")
}

// A member of the buyer's team passes the check: the request goes on to the account's own refusal.
func TestPurchase_AssigneeInTeamPassesTheCheck(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	perms := append([]string{crm.Assign, crm.Read, crm.ReadTeam}, buyerPerms...)
	mine := ids.NewV7().String()
	code, body := buyAssigning(t, perms, team{under: []string{mine}, current: map[string]bool{mine: true}}, mine)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "paid_mode_unavailable")
}

// A buyer who sees the whole company may hand the lead to any member who has not left, and to nobody who has.
func TestPurchase_WholeCompanyAssigneeMustBeCurrent(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	perms := append([]string{crm.Assign, crm.Read, crm.ReadAll}, buyerPerms...)
	here, gone := ids.NewV7().String(), ids.NewV7().String()
	tm := team{current: map[string]bool{here: true}}
	code, body := buyAssigning(t, perms, tm, here)
	require.Equal(t, http.StatusConflict, code, body)
	code, body = buyAssigning(t, perms, tm, gone)
	require.Equal(t, http.StatusUnprocessableEntity, code, body)
	require.Contains(t, body, "assignee_not_eligible")
}

// A malformed assignee id is a bad request, not a lookup.
func TestPurchase_AssigneeMustBeAUUID(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	code, body := buyAssigning(t, append([]string{crm.Assign}, buyerPerms...), team{}, "not-a-uuid")
	require.Equal(t, http.StatusBadRequest, code, body)
}

// Naming yourself is not an assignment to someone else: it needs no assign permission, however the id is cased, and goes on to the
// account's own refusal (this company has no account).
func TestPurchase_NamingYourselfNeedsNoAssignPermission(t *testing.T) {
	t.Parallel()
	claims := tenantClaims(buyerPerms)
	a, _, _ := buildApp(t)
	for _, id := range []string{claims.MembershipID, strings.ToUpper(claims.MembershipID)} {
		rec := doRequest(t, wireMux(t, claims, a), "POST", "/api/v1/marketplace/purchases",
			ports.RequestPurchaseBody{LeadID: ids.NewV7().String(), AssignToMembershipID: id})
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "paid_mode_unavailable")
	}
}

// An eligible assignee never changes the lead's own answer (re-review N4): the lead's visibility is read only to choose 404 over a
// 403 / 422 refusal. Here the company cannot see the lead, yet the assignee passes, so the request goes on to the account and the
// purchase itself (a sold-out lead is that purchase's 409, not a 404 from the precheck), and the lead's detail is never read.
func TestPurchase_AnEligibleAssigneeLeavesTheLeadsOwnAnswerToThePurchase(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	perms := append([]string{crm.Assign, crm.Read, crm.ReadTeam}, buyerPerms...)
	mine := ids.NewV7().String()
	tm := team{under: []string{mine}, current: map[string]bool{mine: true}}
	code, body, market := buyAssigningWith(t, perms, tm, mine, false)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "paid_mode_unavailable", "the account's answer, not a 404 for a lead the precheck could not see")
	require.Zero(t, market.DetailReads, "no detail read for a purchase that assigns")
}

// The verdict first, the lead's visibility only when the verdict refuses: a visible lead keeps the refusal, an invisible one is 404.
func TestPurchase_TheLeadIsProbedOnlyWhenTheAssignVerdictRefuses(t *testing.T) {
	t.Parallel()
	rep := ids.NewV7().String()
	tm := team{under: []string{rep}, current: map[string]bool{rep: true}}
	code, body, market := buyAssigningWith(t, buyerPerms, tm, rep, true) // no assign permission
	require.Equal(t, http.StatusForbidden, code, body)
	require.Equal(t, 1, market.Probes, "one light probe to tell 403 from 404")
	require.Zero(t, market.DetailReads)
}

// soldOutLeads is a lead repository whose every update finds the lead sold out: the slot went between the precheck and the request.
type soldOutLeads struct{ platformlead.Repository }

func (soldOutLeads) UpdateByID(context.Context, platformlead.ID, func(*platformlead.PlatformLead) (bool, error)) error {
	return platformlead.ErrSoldOut
}

// An eligible assignee with a lead that sold out under the request is the purchase's own refusal, 409 lead_sold_out (re-review L3):
// the assign verdict neither hides it nor turns it into a 404.
func TestPurchase_AnEligibleAssigneeAndASoldOutLeadIs409LeadSoldOut(t *testing.T) {
	t.Parallel()
	crm := permission.IdentityPermissions.Crm.Leads
	perms := append([]string{crm.Assign, crm.Read, crm.ReadTeam}, buyerPerms...)
	mine := ids.NewV7().String()
	claims := tenantClaims(perms)
	a, _, accounts := buildApp(t)
	a.LeadTeam, a.Members = team{under: []string{mine}, current: map[string]bool{mine: true}}, team{under: []string{mine}, current: map[string]bool{mine: true}}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	acct, err := leadaccount.NewForTenant(leadaccount.TenantID(claims.TenantID), "Buyer Pharma", "buyer-pharma", now)
	require.NoError(t, err)
	require.NoError(t, accounts.Add(t.Context(), acct))
	allowance, last := 5, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &allowance, &last, nil, leadaccount.BusinessDay(now))
	require.NoError(t, err)
	require.NoError(t, accounts.UpdateByID(t.Context(), leadaccount.TenantID(claims.TenantID), func(l *leadaccount.LeadAccount) (bool, error) {
		return true, l.ChangeEntitlement(e, ids.NewV7().String(), "pilot", now)
	}))
	a.Commands.RequestPurchase = command.NewRequestPurchaseHandler(soldOutLeads{}, func() time.Time { return now }, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) })
	market := platformtest.NewFakeMarketplace()
	a.Queries.GetMarketplaceLead = query.NewGetMarketplaceLeadHandler(market)
	a.Queries.LeadVisible = query.NewLeadVisibleHandler(market)

	rec := doRequest(t, wireMux(t, claims, a), "POST", "/api/v1/marketplace/purchases",
		ports.RequestPurchaseBody{LeadID: ids.NewV7().String(), AssignToMembershipID: mine})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "lead_sold_out")
}
