//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().
// arch-test:raw-sql-reason — the write-off walk reads the receivables projection the Home reads
// (no route answers it) to prove a write-off settles the balance.

// End-to-end attack walks of the discount and write-off approvals (backlog "approvals", design
// 2026-11-29) through the REAL ServeMux against testcontainers Postgres: a client price is
// refused and the product master prices the line; a rep's discount above their limit blocks the
// conversion until someone above them approves it; self-approval, a lead of another team, an
// outranked decider and a revision that supersedes the approval are all refused; a write-off
// within the poster's allowance posts at once, above it waits for the approver and posts in
// their transaction, never above the outstanding balance.

package main

import (
	"context"
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

type approvalsWorld struct {
	f                         e2eFixture
	owner                     registeredTenant
	repTok, leadTok, otherTok string
	rep, lead                 createdMember
	customer, product, quotes string
}

func newApprovalsWorld(t *testing.T) approvalsWorld {
	t.Helper()
	return newApprovalsWorldOn(t, newE2EFixtureAt(t, time.Now))
}

// newApprovalsWorldOn builds the same company and people on a fixture the test chose.
func newApprovalsWorldOn(t *testing.T, f e2eFixture) approvalsWorld {
	t.Helper()
	owner := f.registerAndLogin(t, "approvals")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	lead := f.createMember(t, owner, "lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	other := f.createMember(t, owner, "other")
	f.assignRole(t, owner.AccessToken, other.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	f.setManager(t, owner.AccessToken, rep.membershipID, lead.membershipID)
	return approvalsWorld{
		f: f, owner: owner, rep: rep, lead: lead,
		repTok:   f.loginToken(t, rep.email, rep.password),
		leadTok:  f.loginToken(t, lead.email, lead.password),
		otherTok: f.loginToken(t, other.email, other.password),
		customer: f.seedLeadAssignedTo(t, owner.TenantID, rep.membershipID),
		product:  f.seedPricedProduct(t, owner.TenantID, 10000, 9000),
		quotes:   "/api/v1/orders/quotations",
	}
}

func (w approvalsWorld) quote(t *testing.T, discountBps int32) string {
	t.Helper()
	r := w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, ordersports.CreateQuotationRequest{
		CustomerLeadID: w.customer, Items: []ordersports.QuotationLineRequest{{ProductID: w.product, Quantity: 2, DiscountBps: discountBps}},
	})
	var c ordersports.CreateQuotationResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.status, r.body)
	}
	return c.QuotationID
}

func (w approvalsWorld) getQuote(t *testing.T, tok, id string) ordersports.QuotationDto {
	t.Helper()
	r := w.f.authedJSON(t, http.MethodGet, w.quotes+"/"+id, tok, nil)
	var q ordersports.QuotationDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &q) != nil {
		t.Fatalf("get quotation: %d %s", r.status, r.body)
	}
	return q
}

func wantCode(t *testing.T, what string, r httpResp, status int, code string) {
	t.Helper()
	if r.status != status || (code != "" && decodeErrorCode(t, r.body) != code) {
		t.Fatalf("%s: %d %s, want %d %s", what, r.status, r.body, status, code)
	}
}

// TestE2E_Approvals_AClientPriceIsRefused_TheMasterPricesTheLine is the price-integrity proof.
func TestE2E_Approvals_AClientPriceIsRefused_TheMasterPricesTheLine(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	for field, value := range map[string]any{"unit_sale_paise": 1, "unit_mrp_paise": 99999999, "gst_rate_bps": 0, "sku": "FREE"} {
		body := map[string]any{"customer_lead_id": w.customer, "items": []map[string]any{{"product_id": w.product, "quantity": 2, field: value}}}
		wantCode(t, "a line carrying "+field, w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, body), http.StatusBadRequest, "invalid_body")
	}
	q := w.getQuote(t, w.repTok, w.quote(t, 400))
	li := q.Items[0]
	if li.UnitMrpPaise != 10000 || li.ListRatePaise != 9000 || li.DiscountBps != 400 || li.UnitSalePaise != 8640 || li.GstRateBps != 1800 {
		t.Fatalf("line %+v, want MRP 10000, list 9000, 4%% off = 8640, GST 1800 from the product master", li)
	}
	if q.Discount == nil || q.Discount.Bps != 400 || q.Discount.LimitBps != 500 || q.Discount.Approval != nil {
		t.Fatalf("discount %+v, want 400 against the rep's 500, no approval", q.Discount)
	}
	unknown := map[string]any{"customer_lead_id": w.customer, "items": []map[string]any{{"product_id": "0197a2c0-0000-7000-8000-00000000dead", "quantity": 1}}}
	wantCode(t, "an unknown product", w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, unknown), http.StatusUnprocessableEntity, "product_not_found")
	over := map[string]any{"customer_lead_id": w.customer, "items": []map[string]any{{"product_id": w.product, "quantity": 1, "discount_bps": 10000}}}
	wantCode(t, "a whole discount", w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, over), http.StatusUnprocessableEntity, "validation_failed")
}

// TestE2E_Approvals_ATypedRate: pricing.rate_override (on by default) lets a member holding
// orders.quotations.override_rate type a line's rate; a rep without it is refused and nothing is
// stored; the typed rate's discount is measured from the master's list rate and counts against the
// typist's own limit (the lead's 8% converts, a rate above the list is refused).
func TestE2E_Approvals_ATypedRate(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	typed := func(rate int64) map[string]any {
		return map[string]any{"customer_lead_id": w.customer, "items": []map[string]any{{"product_id": w.product, "quantity": 2, "unit_rate_paise": rate}}}
	}
	wantCode(t, "a rep types a rate", w.f.authedJSON(t, http.MethodPost, w.quotes, w.repTok, typed(8280)), http.StatusUnprocessableEntity, "rate_override_not_allowed")
	wantCode(t, "the lead types a rate above the list", w.f.authedJSON(t, http.MethodPost, w.quotes, w.leadTok, typed(9001)), http.StatusUnprocessableEntity, "validation_failed")
	r := w.f.authedJSON(t, http.MethodPost, w.quotes, w.leadTok, typed(8280))
	var c ordersports.CreateQuotationResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
		t.Fatalf("the lead types 8,280: %d %s", r.status, r.body)
	}
	q := w.getQuote(t, w.leadTok, c.QuotationID)
	if li := q.Items[0]; li.UnitSalePaise != 8280 || li.ListRatePaise != 9000 || li.DiscountBps != 800 || !li.RateOverridden || li.UnitMrpPaise != 10000 {
		t.Fatalf("typed line %+v, want 8,280 against the list 9,000: 8%%, marked typed", li)
	}
	if q.Discount == nil || q.Discount.Bps != 800 || q.Discount.LimitBps != 800 {
		t.Fatalf("discount %+v, want 800 against the lead's 800", q.Discount)
	}
	if cv := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+c.QuotationID+"/approve", w.leadTok, nil); cv.status != http.StatusOK {
		t.Fatalf("the lead converts within their own limit: %d %s", cv.status, cv.body)
	}
}

// TestE2E_Approvals_DiscountWalk: the rep's 8% needs approval; only their lead may give it; a
// revision supersedes it.
func TestE2E_Approvals_DiscountWalk(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	q := w.quote(t, 800)
	wantCode(t, "convert above the rep's limit", w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/approve", w.repTok, nil), http.StatusConflict, "discount_approval_required")

	ask := func() httpResp {
		return w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	}
	r := ask()
	var created ordersports.CreatedIDResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask: %d %s", r.status, r.body)
	}
	wantCode(t, "a second ask", ask(), http.StatusConflict, "approval_pending")
	if d := w.getQuote(t, w.repTok, q).Discount; d.Approval == nil || d.Approval.State != "pending" || d.Approval.RequestID != created.ID {
		t.Fatalf("quotation discount %+v, want the pending request", d)
	}

	path := "/api/v1/orders/approvals/" + created.ID
	wantCode(t, "the rep approves their own", w.f.authedJSON(t, http.MethodPost, path+"/approve", w.repTok, nil), http.StatusForbidden, "self_decision")
	wantCode(t, "a lead of another team", w.f.authedJSON(t, http.MethodPost, path+"/approve", w.otherTok, nil), http.StatusNotFound, "approval_not_found")
	wantCode(t, "a lead of another team reads it", w.f.authedJSON(t, http.MethodGet, path, w.otherTok, nil), http.StatusNotFound, "approval_not_found")

	box := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.leadTok, nil)
	var page ordersports.ListApprovalsResponse
	if box.status != http.StatusOK || json.Unmarshal(box.body, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != created.ID || !page.Items[0].CanDecide {
		t.Fatalf("the lead's box: %d %s", box.status, box.body)
	}
	if it := page.Items[0]; it.Value != 800 || it.Limit != 500 || it.Ref == "" || it.RequesterID != w.rep.membershipID {
		t.Fatalf("the row %+v", it)
	}
	other := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.otherTok, nil)
	if other.status != http.StatusOK || json.Unmarshal(other.body, &page) != nil || len(page.Items) != 0 {
		t.Fatalf("another lead's box: %d %s, want empty", other.status, other.body)
	}

	ap := w.f.authedJSON(t, http.MethodPost, path+"/approve", w.leadTok, nil)
	var decided ordersports.ApprovalDto
	if ap.status != http.StatusOK || json.Unmarshal(ap.body, &decided) != nil || decided.State != "approved" || decided.DecidedByID != w.lead.membershipID {
		t.Fatalf("the lead approves: %d %s", ap.status, ap.body)
	}
	wantCode(t, "approve again", w.f.authedJSON(t, http.MethodPost, path+"/approve", w.leadTok, nil), http.StatusConflict, "invalid_state_transition")

	// A revision supersedes the approval: the new revision needs its own.
	rv := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/revise", w.repTok, ordersports.ReviseQuotationRequest{
		Items: []ordersports.QuotationLineRequest{{ProductID: w.product, Quantity: 3, DiscountBps: 800}},
	})
	if rv.status != http.StatusOK {
		t.Fatalf("revise: %d %s", rv.status, rv.body)
	}
	got := w.f.authedJSON(t, http.MethodGet, path, w.repTok, nil)
	if json.Unmarshal(got.body, &decided) != nil || decided.State != "superseded" {
		t.Fatalf("the approval after the revision: %d %s, want superseded", got.status, got.body)
	}
	wantCode(t, "convert the revised quote", w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/approve", w.repTok, nil), http.StatusConflict, "discount_approval_required")

	r = ask()
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask again: %d %s", r.status, r.body)
	}
	if ap := w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.leadTok, nil); ap.status != http.StatusOK {
		t.Fatalf("approve the new revision: %d %s", ap.status, ap.body)
	}
	if cv := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/approve", w.repTok, nil); cv.status != http.StatusOK {
		t.Fatalf("convert with the approval: %d %s", cv.status, cv.body)
	}
}

// TestE2E_Approvals_ConvertingByActingEmptiesTheBox (APR-I3): the rep asks for 8%; their lead, whose
// own limit covers it, converts the quotation directly; the request is superseded in the same
// transaction, so it leaves the lead's decide box and can no longer be approved.
func TestE2E_Approvals_ConvertingByActingEmptiesTheBox(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	q := w.quote(t, 800)
	r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask: %d %s", r.status, r.body)
	}
	if cv := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/approve", w.leadTok, nil); cv.status != http.StatusOK {
		t.Fatalf("the lead converts by acting: %d %s", cv.status, cv.body)
	}
	box := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.leadTok, nil)
	var page ordersports.ListApprovalsResponse
	if box.status != http.StatusOK || json.Unmarshal(box.body, &page) != nil || len(page.Items) != 0 {
		t.Fatalf("the lead's box after the conversion: %d %s, want empty", box.status, box.body)
	}
	var got ordersports.ApprovalDto
	if g := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals/"+created.ID, w.repTok, nil); g.status != http.StatusOK || json.Unmarshal(g.body, &got) != nil || got.State != "superseded" {
		t.Fatalf("the rep's request after the conversion: %d %s, want superseded", g.status, g.body)
	}
	wantCode(t, "approve after the conversion", w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.leadTok, nil), http.StatusConflict, "invalid_state_transition")
}

// TestE2E_Approvals_PricingRules (APR-I8): a new quote's editor reads the caller's own limit and
// whether a typed rate is taken from them: the rep's 5% and no typed rate, the lead's 8% and a typed
// rate; a member who cannot quote is refused.
func TestE2E_Approvals_PricingRules(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	read := func(tok string) ordersports.QuotationPricingRulesDto {
		t.Helper()
		r := w.f.authedJSON(t, http.MethodGet, w.quotes+"/pricing-rules", tok, nil)
		var v ordersports.QuotationPricingRulesDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &v) != nil {
			t.Fatalf("pricing rules: %d %s", r.status, r.body)
		}
		return v
	}
	if v := read(w.repTok); v.LimitBps != 500 || !v.DiscountEnabled || v.RateOverrideAllowed || v.CapBps < 500 {
		t.Fatalf("the rep's rules %+v, want 5%%, discounts on, no typed rate", v)
	}
	if v := read(w.leadTok); v.LimitBps != 800 || !v.RateOverrideAllowed {
		t.Fatalf("the lead's rules %+v, want 8%% and a typed rate", v)
	}
	nobody := w.f.createMember(t, w.owner, "nobody")
	wantCode(t, "a member who cannot quote", w.f.authedJSON(t, http.MethodGet, w.quotes+"/pricing-rules", w.f.loginToken(t, nobody.email, nobody.password), nil), http.StatusForbidden, "")
}

// TestE2E_Approvals_ARequesterWhoLostTheAskingPermissionStillWithdraws (APR-M13): the rep asks, then
// loses orders.quotations.manage (a revoke); with only read permissions left they still see their own
// request and take it back.
func TestE2E_Approvals_ARequesterWhoLostTheAskingPermissionStillWithdraws(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	q := w.quote(t, 800)
	r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask: %d %s", r.status, r.body)
	}
	w.f.grantOverrides(t, w.owner.AccessToken, w.rep.membershipID, []string{}, []string{permission.IdentityPermissions.Orders.Quotations.Manage})
	tok := w.f.loginToken(t, w.rep.email, w.rep.password)
	if g := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", tok, nil); g.status != http.StatusOK {
		t.Fatalf("the rep's own box after the revoke: %d %s", g.status, g.body)
	}
	var withdrawn ordersports.ApprovalDto
	if c := w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/cancel", tok, nil); c.status != http.StatusOK || json.Unmarshal(c.body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the rep withdraws after the revoke: %d %s, want 200 withdrawn", c.status, c.body)
	}
	wantCode(t, "approve stays an approvers' route", w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", tok, nil), http.StatusForbidden, "")
}

// TestE2E_Approvals_AboveTheLeadsLimit: the lead's 8% does not cover 10%; the owner (no limit
// below the cap) may decide it, and nobody may ask above the company cap.
func TestE2E_Approvals_AboveTheLeadsLimit(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	q := w.quote(t, 1000)
	r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "a large chain wants 10% off"})
	var created ordersports.CreatedIDResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask: %d %s", r.status, r.body)
	}
	path := "/api/v1/orders/approvals/" + created.ID
	wantCode(t, "the lead over their limit", w.f.authedJSON(t, http.MethodPost, path+"/approve", w.leadTok, nil), http.StatusForbidden, "over_your_limit")
	wantCode(t, "reject without a reason", w.f.authedJSON(t, http.MethodPost, path+"/reject", w.owner.AccessToken, ordersports.RejectApprovalRequest{}), http.StatusUnprocessableEntity, "approval_invalid")
	if rj := w.f.authedJSON(t, http.MethodPost, path+"/reject", w.owner.AccessToken, ordersports.RejectApprovalRequest{Reason: "margin too thin"}); rj.status != http.StatusOK {
		t.Fatalf("the owner rejects: %d %s", rj.status, rj.body)
	}
	if d := w.getQuote(t, w.repTok, q).Discount; d.Approval == nil || d.Approval.State != "rejected" || d.Approval.DecisionReason != "margin too thin" {
		t.Fatalf("the quotation's discount %+v, want the rejection and its reason", d)
	}

	// The requester takes a pending request back (POST …/cancel); nobody else may.
	q2 := w.quote(t, 900)
	r = w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q2+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "a festival offer for this chain"})
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask on the second quote: %d %s", r.status, r.body)
	}
	cancel := "/api/v1/orders/approvals/" + created.ID + "/cancel"
	wantCode(t, "the lead cancels the rep's request", w.f.authedJSON(t, http.MethodPost, cancel, w.leadTok, nil), http.StatusForbidden, "not_requester")
	var withdrawn ordersports.ApprovalDto
	if c := w.f.authedJSON(t, http.MethodPost, cancel, w.repTok, nil); c.status != http.StatusOK || json.Unmarshal(c.body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the rep cancels their own: %d %s, want 200 withdrawn", c.status, c.body)
	}
}

// TestE2E_Approvals_TheRoutesNeedAnApprovalsPermission: the approvals reads and decisions are gated
// (any of quotations.manage, write_offs.manage, discounts.approve, write_offs.approve): a member who
// may neither ask nor decide is refused before the decide rule runs.
func TestE2E_Approvals_TheRoutesNeedAnApprovalsPermission(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	nobody := w.f.createMember(t, w.owner, "nobody")
	tok := w.f.loginToken(t, nobody.email, nobody.password)
	for _, r := range []httpResp{
		w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", tok, nil),
		w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals/0197a2c0-0000-7000-8000-00000000beef", tok, nil),
		w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/0197a2c0-0000-7000-8000-00000000beef/cancel", tok, nil),
	} {
		if r.status != http.StatusForbidden {
			t.Errorf("a member with no approvals permission: %d %s, want 403", r.status, r.body)
		}
	}
	if r := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", w.repTok, nil); r.status != http.StatusOK {
		t.Fatalf("a rep who quotes reads their own box: %d %s", r.status, r.body)
	}
}

// TestE2E_Approvals_WriteOffWalk: an accounts executive's write-off goes to the accounts manager
// and posts in their transaction; the manager's ₹500 posts at once; never above the outstanding.
func TestE2E_Approvals_WriteOffWalk(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "writeoffs")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	exec := f.createMember(t, owner, "accexec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, roleID(role.SystemRoles.Tenant.AccountsExecutive))
	mgr := f.createMember(t, owner, "accmgr")
	f.assignRole(t, owner.AccessToken, mgr.membershipID, roleID(role.SystemRoles.Tenant.AccountsManager))
	f.setManager(t, owner.AccessToken, exec.membershipID, mgr.membershipID)
	execTok, mgrTok := f.loginToken(t, exec.email, exec.password), f.loginToken(t, mgr.email, mgr.password)

	orderPath := ordersInvoicedOrder(t, f, owner.AccessToken) // 106200 billed, 25000 token paid: 81200 owed
	wo := func(tok string, amount int64, reason string) httpResp {
		return f.authedJSON(t, http.MethodPost, orderPath+"/write-offs", tok, ordersports.PostWriteOffRequest{AmountPaise: amount, Reason: reason})
	}
	wantCode(t, "above the outstanding", wo(owner.AccessToken, 81201, "the customer stopped paying"), http.StatusUnprocessableEntity, "exceeds_outstanding")

	r := wo(execTok, 4500, "short payment on delivery")
	var res ordersports.PostWriteOffResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &res) != nil || res.Status != "pending_approval" {
		t.Fatalf("the executive's write-off: %d %s, want pending_approval", r.status, r.body)
	}
	if ap := f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+res.ID+"/approve", mgrTok, nil); ap.status != http.StatusOK {
		t.Fatalf("the manager approves: %d %s", ap.status, ap.body)
	}
	r = wo(mgrTok, 50000, "round-off agreed with the customer")
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &res) != nil || res.Status != "posted" {
		t.Fatalf("the manager's ₹500: %d %s, want posted", r.status, r.body)
	}
	var list ordersports.ListWriteOffsResponse
	lr := f.authedJSON(t, http.MethodGet, orderPath+"/write-offs", owner.AccessToken, nil)
	if lr.status != http.StatusOK || json.Unmarshal(lr.body, &list) != nil || len(list.Items) != 2 || list.HasMore ||
		list.Items[0].NumberDisplay != "WO-0001" || list.Items[0].AmountPaise != 4500 || list.Items[0].ApprovalRequestID == "" ||
		list.Items[1].NumberDisplay != "WO-0002" || list.Items[1].ApprovalRequestID != "" {
		t.Fatalf("the order's write-offs: %d %s", lr.status, lr.body)
	}
	// keyset pages, oldest first: one row a page, the cursor leads to the second and no further
	var first, second ordersports.ListWriteOffsResponse
	p1 := f.authedJSON(t, http.MethodGet, orderPath+"/write-offs?page_size=1", owner.AccessToken, nil)
	if p1.status != http.StatusOK || json.Unmarshal(p1.body, &first) != nil || len(first.Items) != 1 || !first.HasMore ||
		first.NextCursor == "" || first.Items[0].NumberDisplay != "WO-0001" {
		t.Fatalf("first page of one: %d %s", p1.status, p1.body)
	}
	p2 := f.authedJSON(t, http.MethodGet, orderPath+"/write-offs?page_size=1&cursor="+url.QueryEscape(first.NextCursor), owner.AccessToken, nil)
	if p2.status != http.StatusOK || json.Unmarshal(p2.body, &second) != nil || len(second.Items) != 1 || second.HasMore ||
		second.Items[0].NumberDisplay != "WO-0002" {
		t.Fatalf("second page of one: %d %s", p2.status, p2.body)
	}
	// 81200 - 4500 - 50000 = 26700 still owed: the projection follows.
	var owed int64
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owed, err = orderstest.OutstandingOfOrder(ctx, tx, tenant.ID(owner.TenantID), orderPath[len("/api/v1/orders/orders/"):])
		return err
	})
	if err != nil || owed != 26700 {
		t.Fatalf("outstanding %d (%v), want 26700", owed, err)
	}
	// The order read answers Go's receivable (APR-I9): the web shows it, never re-computes it.
	var got ordersports.OrderDto
	if g := f.authedJSON(t, http.MethodGet, orderPath, owner.AccessToken, nil); g.status != http.StatusOK || json.Unmarshal(g.body, &got) != nil ||
		got.Receivable == nil || got.Receivable.OutstandingPaise != 26700 || got.Receivable.WrittenOffPaise != 54500 || got.Receivable.BilledPaise != 106200 {
		t.Fatalf("the order's receivable: %d %s, want outstanding 26700, written off 54500 of 106200", g.status, g.body)
	}
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	wantCode(t, "a rep cannot write off", f.authedJSON(t, http.MethodPost, orderPath+"/write-offs", f.loginToken(t, rep.email, rep.password),
		ordersports.PostWriteOffRequest{AmountPaise: 1, Reason: "x"}), http.StatusForbidden, "")
}
