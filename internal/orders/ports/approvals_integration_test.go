//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end attack walks of the discount and write-off approvals (backlog "approvals", design
// 2026-11-29) through the REAL ServeMux against testcontainers Postgres: a client price is
// refused and the product master prices the line; a rep's discount above their limit blocks the
// conversion until someone above them approves it; self-approval, a lead of another team, an
// outranked decider and a revision that supersedes the approval are all refused; a write-off
// within the poster's allowance posts at once, above it waits for the approver and posts in
// their transaction, never above the outstanding balance.

package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestHTTP_Approvals_AClientPriceIsRefused_TheMasterPricesTheLine is the price-integrity proof.
func TestHTTP_Approvals_AClientPriceIsRefused_TheMasterPricesTheLine(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	for field, value := range map[string]any{"unit_sale_paise": 1, "unit_mrp_paise": 99999999, "gst_rate_bps": 0, "sku": "FREE"} {
		body := map[string]any{"customer_lead_id": w.Customer, "items": []map[string]any{{"product_id": w.Product, "quantity": 2, field: value}}}
		hosttest.WantCode(t, "a line carrying "+field, w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, body), http.StatusBadRequest, "invalid_body")
	}
	q := w.GetQuote(t, w.RepTok, w.Quote(t, 400))
	li := q.Items[0]
	if li.UnitMrpPaise != 10000 || li.ListRatePaise != 9000 || li.DiscountBps != 400 || li.UnitSalePaise != 8640 || li.GstRateBps != 1800 {
		t.Fatalf("line %+v, want MRP 10000, list 9000, 4%% off = 8640, GST 1800 from the product master", li)
	}
	if q.Discount == nil || q.Discount.Bps != 400 || q.Discount.LimitBps != 500 || q.Discount.Approval != nil {
		t.Fatalf("discount %+v, want 400 against the rep's 500, no approval", q.Discount)
	}
	unknown := map[string]any{"customer_lead_id": w.Customer, "items": []map[string]any{{"product_id": "0197a2c0-0000-7000-8000-00000000dead", "quantity": 1}}}
	hosttest.WantCode(t, "an unknown product", w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, unknown), http.StatusUnprocessableEntity, "product_not_found")
	over := map[string]any{"customer_lead_id": w.Customer, "items": []map[string]any{{"product_id": w.Product, "quantity": 1, "discount_bps": 10000}}}
	hosttest.WantCode(t, "a whole discount", w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, over), http.StatusUnprocessableEntity, "validation_failed")
}

// TestHTTP_Approvals_ATypedRate: pricing.rate_override (on by default) lets a member holding
// orders.quotations.override_rate type a line's rate; a rep without it is refused and nothing is
// stored; the typed rate's discount is measured from the master's list rate and counts against the
// typist's own limit (the lead's 8% converts, a rate above the list is refused).
func TestHTTP_Approvals_ATypedRate(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	typed := func(rate int64) map[string]any {
		return map[string]any{"customer_lead_id": w.Customer, "items": []map[string]any{{"product_id": w.Product, "quantity": 2, "unit_rate_paise": rate}}}
	}
	hosttest.WantCode(t, "a rep types a rate", w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, typed(8280)), http.StatusUnprocessableEntity, "rate_override_not_allowed")
	hosttest.WantCode(t, "the lead types a rate above the list", w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.LeadTok, typed(9001)), http.StatusUnprocessableEntity, "validation_failed")
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.LeadTok, typed(8280))
	var c ordersports.CreateQuotationResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("the lead types 8,280: %d %s", r.Status, r.Body)
	}
	q := w.GetQuote(t, w.LeadTok, c.QuotationID)
	if li := q.Items[0]; li.UnitSalePaise != 8280 || li.ListRatePaise != 9000 || li.DiscountBps != 800 || !li.RateOverridden || li.UnitMrpPaise != 10000 {
		t.Fatalf("typed line %+v, want 8,280 against the list 9,000: 8%%, marked typed", li)
	}
	if q.Discount == nil || q.Discount.Bps != 800 || q.Discount.LimitBps != 800 {
		t.Fatalf("discount %+v, want 800 against the lead's 800", q.Discount)
	}
	if cv := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+c.QuotationID+"/approve", w.LeadTok, nil); cv.Status != http.StatusOK {
		t.Fatalf("the lead converts within their own limit: %d %s", cv.Status, cv.Body)
	}
}

// TestHTTP_Approvals_DiscountWalk: the rep's 8% needs approval; only their lead may give it; a
// revision supersedes it.
func TestHTTP_Approvals_DiscountWalk(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	q := w.Quote(t, 800)
	hosttest.WantCode(t, "convert above the rep's limit", w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/approve", w.RepTok, nil), http.StatusConflict, "discount_approval_required")

	ask := func() hosttest.HttpResp {
		return w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	}
	r := ask()
	var created ordersports.CreatedIDResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask: %d %s", r.Status, r.Body)
	}
	hosttest.WantCode(t, "a second ask", ask(), http.StatusConflict, "approval_pending")
	if d := w.GetQuote(t, w.RepTok, q).Discount; d.Approval == nil || d.Approval.State != "pending" || d.Approval.RequestID != created.ID {
		t.Fatalf("quotation discount %+v, want the pending request", d)
	}

	path := "/api/v1/orders/approvals/" + created.ID
	hosttest.WantCode(t, "the rep approves their own", w.F.AuthedJSON(t, http.MethodPost, path+"/approve", w.RepTok, nil), http.StatusForbidden, "self_decision")
	hosttest.WantCode(t, "a lead of another team", w.F.AuthedJSON(t, http.MethodPost, path+"/approve", w.OtherTok, nil), http.StatusNotFound, "approval_not_found")
	hosttest.WantCode(t, "a lead of another team reads it", w.F.AuthedJSON(t, http.MethodGet, path, w.OtherTok, nil), http.StatusNotFound, "approval_not_found")

	box := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.LeadTok, nil)
	var page ordersports.ListApprovalsResponse
	if box.Status != http.StatusOK || json.Unmarshal(box.Body, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != created.ID || !page.Items[0].CanDecide {
		t.Fatalf("the lead's box: %d %s", box.Status, box.Body)
	}
	if it := page.Items[0]; it.Value != 800 || it.Limit != 500 || it.Ref == "" || it.RequesterID != w.Rep.MembershipID {
		t.Fatalf("the row %+v", it)
	}
	other := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.OtherTok, nil)
	if other.Status != http.StatusOK || json.Unmarshal(other.Body, &page) != nil || len(page.Items) != 0 {
		t.Fatalf("another lead's box: %d %s, want empty", other.Status, other.Body)
	}

	ap := w.F.AuthedJSON(t, http.MethodPost, path+"/approve", w.LeadTok, nil)
	var decided ordersports.ApprovalDto
	if ap.Status != http.StatusOK || json.Unmarshal(ap.Body, &decided) != nil || decided.State != "approved" || decided.DecidedByID != w.Lead.MembershipID {
		t.Fatalf("the lead approves: %d %s", ap.Status, ap.Body)
	}
	hosttest.WantCode(t, "approve again", w.F.AuthedJSON(t, http.MethodPost, path+"/approve", w.LeadTok, nil), http.StatusConflict, "invalid_state_transition")

	// A revision supersedes the approval: the new revision needs its own.
	rv := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/revise", w.RepTok, ordersports.ReviseQuotationRequest{
		Items: []ordersports.QuotationLineRequest{{ProductID: w.Product, Quantity: 3, DiscountBps: 800}},
	})
	if rv.Status != http.StatusOK {
		t.Fatalf("revise: %d %s", rv.Status, rv.Body)
	}
	got := w.F.AuthedJSON(t, http.MethodGet, path, w.RepTok, nil)
	if json.Unmarshal(got.Body, &decided) != nil || decided.State != "superseded" {
		t.Fatalf("the approval after the revision: %d %s, want superseded", got.Status, got.Body)
	}
	hosttest.WantCode(t, "convert the revised quote", w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/approve", w.RepTok, nil), http.StatusConflict, "discount_approval_required")

	r = ask()
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask again: %d %s", r.Status, r.Body)
	}
	if ap := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.LeadTok, nil); ap.Status != http.StatusOK {
		t.Fatalf("approve the new revision: %d %s", ap.Status, ap.Body)
	}
	if cv := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/approve", w.RepTok, nil); cv.Status != http.StatusOK {
		t.Fatalf("convert with the approval: %d %s", cv.Status, cv.Body)
	}
}

// TestHTTP_Approvals_ConvertingByActingEmptiesTheBox (APR-I3): the rep asks for 8%; their lead, whose
// own limit covers it, converts the quotation directly; the request is superseded in the same
// transaction, so it leaves the lead's decide box and can no longer be approved.
func TestHTTP_Approvals_ConvertingByActingEmptiesTheBox(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	q := w.Quote(t, 800)
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask: %d %s", r.Status, r.Body)
	}
	if cv := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/approve", w.LeadTok, nil); cv.Status != http.StatusOK {
		t.Fatalf("the lead converts by acting: %d %s", cv.Status, cv.Body)
	}
	box := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=to_decide&kind=discount", w.LeadTok, nil)
	var page ordersports.ListApprovalsResponse
	if box.Status != http.StatusOK || json.Unmarshal(box.Body, &page) != nil || len(page.Items) != 0 {
		t.Fatalf("the lead's box after the conversion: %d %s, want empty", box.Status, box.Body)
	}
	var got ordersports.ApprovalDto
	if g := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals/"+created.ID, w.RepTok, nil); g.Status != http.StatusOK || json.Unmarshal(g.Body, &got) != nil || got.State != "superseded" {
		t.Fatalf("the rep's request after the conversion: %d %s, want superseded", g.Status, g.Body)
	}
	hosttest.WantCode(t, "approve after the conversion", w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.LeadTok, nil), http.StatusConflict, "invalid_state_transition")
}

// TestHTTP_Approvals_PricingRules (APR-I8): a new quote's editor reads the caller's own limit and
// whether a typed rate is taken from them: the rep's 5% and no typed rate, the lead's 8% and a typed
// rate; a member who cannot quote is refused.
func TestHTTP_Approvals_PricingRules(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	read := func(tok string) ordersports.QuotationPricingRulesDto {
		t.Helper()
		r := w.F.AuthedJSON(t, http.MethodGet, w.Quotes+"/pricing-rules", tok, nil)
		var v ordersports.QuotationPricingRulesDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &v) != nil {
			t.Fatalf("pricing rules: %d %s", r.Status, r.Body)
		}
		return v
	}
	if v := read(w.RepTok); v.LimitBps != 500 || !v.DiscountEnabled || v.RateOverrideAllowed || v.CapBps < 500 {
		t.Fatalf("the rep's rules %+v, want 5%%, discounts on, no typed rate", v)
	}
	if v := read(w.LeadTok); v.LimitBps != 800 || !v.RateOverrideAllowed {
		t.Fatalf("the lead's rules %+v, want 8%% and a typed rate", v)
	}
	nobody := w.F.CreateMember(t, w.Owner, "nobody")
	hosttest.WantCode(t, "a member who cannot quote", w.F.AuthedJSON(t, http.MethodGet, w.Quotes+"/pricing-rules", w.F.LoginToken(t, nobody.Email, nobody.Password), nil), http.StatusForbidden, "")
}

// TestHTTP_Approvals_ARequesterWhoLostTheAskingPermissionStillWithdraws (APR-M13): the rep asks, then
// loses orders.quotations.manage (a revoke); with only read permissions left they still see their own
// request and take it back.
func TestHTTP_Approvals_ARequesterWhoLostTheAskingPermissionStillWithdraws(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	q := w.Quote(t, 800)
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask: %d %s", r.Status, r.Body)
	}
	w.F.GrantOverrides(t, w.Owner.AccessToken, w.Rep.MembershipID, []string{}, []string{permission.IdentityPermissions.Orders.Quotations.Manage})
	tok := w.F.LoginToken(t, w.Rep.Email, w.Rep.Password)
	if g := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", tok, nil); g.Status != http.StatusOK {
		t.Fatalf("the rep's own box after the revoke: %d %s", g.Status, g.Body)
	}
	var withdrawn ordersports.ApprovalDto
	if c := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/cancel", tok, nil); c.Status != http.StatusOK || json.Unmarshal(c.Body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the rep withdraws after the revoke: %d %s, want 200 withdrawn", c.Status, c.Body)
	}
	hosttest.WantCode(t, "approve stays an approvers' route", w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", tok, nil), http.StatusForbidden, "")
}

// TestHTTP_Approvals_AboveTheLeadsLimit: the lead's 8% does not cover 10%; the owner (no limit
// below the cap) may decide it, and nobody may ask above the company cap.
func TestHTTP_Approvals_AboveTheLeadsLimit(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	q := w.Quote(t, 1000)
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "a large chain wants 10% off"})
	var created ordersports.CreatedIDResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask: %d %s", r.Status, r.Body)
	}
	path := "/api/v1/orders/approvals/" + created.ID
	hosttest.WantCode(t, "the lead over their limit", w.F.AuthedJSON(t, http.MethodPost, path+"/approve", w.LeadTok, nil), http.StatusForbidden, "over_your_limit")
	hosttest.WantCode(t, "reject without a reason", w.F.AuthedJSON(t, http.MethodPost, path+"/reject", w.Owner.AccessToken, ordersports.RejectApprovalRequest{}), http.StatusUnprocessableEntity, "approval_invalid")
	if rj := w.F.AuthedJSON(t, http.MethodPost, path+"/reject", w.Owner.AccessToken, ordersports.RejectApprovalRequest{Reason: "margin too thin"}); rj.Status != http.StatusOK {
		t.Fatalf("the owner rejects: %d %s", rj.Status, rj.Body)
	}
	if d := w.GetQuote(t, w.RepTok, q).Discount; d.Approval == nil || d.Approval.State != "rejected" || d.Approval.DecisionReason != "margin too thin" {
		t.Fatalf("the quotation's discount %+v, want the rejection and its reason", d)
	}

	// The requester takes a pending request back (POST …/cancel); nobody else may.
	q2 := w.Quote(t, 900)
	r = w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q2+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "a festival offer for this chain"})
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask on the second quote: %d %s", r.Status, r.Body)
	}
	cancel := "/api/v1/orders/approvals/" + created.ID + "/cancel"
	hosttest.WantCode(t, "the lead cancels the rep's request", w.F.AuthedJSON(t, http.MethodPost, cancel, w.LeadTok, nil), http.StatusForbidden, "not_requester")
	var withdrawn ordersports.ApprovalDto
	if c := w.F.AuthedJSON(t, http.MethodPost, cancel, w.RepTok, nil); c.Status != http.StatusOK || json.Unmarshal(c.Body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the rep cancels their own: %d %s, want 200 withdrawn", c.Status, c.Body)
	}
}

// TestHTTP_Approvals_TheRoutesNeedAnApprovalsPermission: the approvals reads and decisions are gated
// (any of quotations.manage, write_offs.manage, discounts.approve, write_offs.approve): a member who
// may neither ask nor decide is refused before the decide rule runs.
func TestHTTP_Approvals_TheRoutesNeedAnApprovalsPermission(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	nobody := w.F.CreateMember(t, w.Owner, "nobody")
	tok := w.F.LoginToken(t, nobody.Email, nobody.Password)
	for _, r := range []hosttest.HttpResp{
		w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", tok, nil),
		w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals/0197a2c0-0000-7000-8000-00000000beef", tok, nil),
		w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/0197a2c0-0000-7000-8000-00000000beef/cancel", tok, nil),
	} {
		if r.Status != http.StatusForbidden {
			t.Errorf("a member with no approvals permission: %d %s, want 403", r.Status, r.Body)
		}
	}
	if r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals?box=mine", w.RepTok, nil); r.Status != http.StatusOK {
		t.Fatalf("a rep who quotes reads their own box: %d %s", r.Status, r.Body)
	}
}

// TestHTTP_Approvals_WriteOffWalk: an accounts executive's write-off goes to the accounts manager
// and posts in their transaction; the manager's ₹500 posts at once; never above the outstanding.
func TestHTTP_Approvals_WriteOffWalk(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "writeoffs")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	exec := f.CreateMember(t, owner, "accexec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, roleID(role.SystemRoles.Tenant.AccountsExecutive))
	mgr := f.CreateMember(t, owner, "accmgr")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, roleID(role.SystemRoles.Tenant.AccountsManager))
	f.SetManager(t, owner.AccessToken, exec.MembershipID, mgr.MembershipID)
	execTok, mgrTok := f.LoginToken(t, exec.Email, exec.Password), f.LoginToken(t, mgr.Email, mgr.Password)

	orderPath := hosttest.OrdersInvoicedOrder(t, f, owner.AccessToken) // 106200 billed, 25000 token paid: 81200 owed
	wo := func(tok string, amount int64, reason string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, orderPath+"/write-offs", tok, ordersports.PostWriteOffRequest{AmountPaise: amount, Reason: reason})
	}
	hosttest.WantCode(t, "above the outstanding", wo(owner.AccessToken, 81201, "the customer stopped paying"), http.StatusUnprocessableEntity, "exceeds_outstanding")

	r := wo(execTok, 4500, "short payment on delivery")
	var res ordersports.PostWriteOffResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &res) != nil || res.Status != "pending_approval" {
		t.Fatalf("the executive's write-off: %d %s, want pending_approval", r.Status, r.Body)
	}
	if ap := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+res.ID+"/approve", mgrTok, nil); ap.Status != http.StatusOK {
		t.Fatalf("the manager approves: %d %s", ap.Status, ap.Body)
	}
	r = wo(mgrTok, 50000, "round-off agreed with the customer")
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &res) != nil || res.Status != "posted" {
		t.Fatalf("the manager's ₹500: %d %s, want posted", r.Status, r.Body)
	}
	var list ordersports.ListWriteOffsResponse
	lr := f.AuthedJSON(t, http.MethodGet, orderPath+"/write-offs", owner.AccessToken, nil)
	if lr.Status != http.StatusOK || json.Unmarshal(lr.Body, &list) != nil || len(list.Items) != 2 || list.HasMore ||
		list.Items[0].NumberDisplay != "WO-0001" || list.Items[0].AmountPaise != 4500 || list.Items[0].ApprovalRequestID == "" ||
		list.Items[1].NumberDisplay != "WO-0002" || list.Items[1].ApprovalRequestID != "" {
		t.Fatalf("the order's write-offs: %d %s", lr.Status, lr.Body)
	}
	// keyset pages, oldest first: one row a page, the cursor leads to the second and no further
	var first, second ordersports.ListWriteOffsResponse
	p1 := f.AuthedJSON(t, http.MethodGet, orderPath+"/write-offs?page_size=1", owner.AccessToken, nil)
	if p1.Status != http.StatusOK || json.Unmarshal(p1.Body, &first) != nil || len(first.Items) != 1 || !first.HasMore ||
		first.NextCursor == "" || first.Items[0].NumberDisplay != "WO-0001" {
		t.Fatalf("first page of one: %d %s", p1.Status, p1.Body)
	}
	p2 := f.AuthedJSON(t, http.MethodGet, orderPath+"/write-offs?page_size=1&cursor="+url.QueryEscape(first.NextCursor), owner.AccessToken, nil)
	if p2.Status != http.StatusOK || json.Unmarshal(p2.Body, &second) != nil || len(second.Items) != 1 || second.HasMore ||
		second.Items[0].NumberDisplay != "WO-0002" {
		t.Fatalf("second page of one: %d %s", p2.Status, p2.Body)
	}
	// 81200 - 4500 - 50000 = 26700 still owed: the projection follows.
	var owed int64
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(owner.TenantID), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owed, err = orderstest.OutstandingOfOrder(ctx, tx, tenancy.ID(owner.TenantID), orderPath[len("/api/v1/orders/orders/"):])
		return err
	})
	if err != nil || owed != 26700 {
		t.Fatalf("outstanding %d (%v), want 26700", owed, err)
	}
	// The order read answers Go's receivable (APR-I9): the web shows it, never re-computes it.
	var got ordersports.OrderDto
	if g := f.AuthedJSON(t, http.MethodGet, orderPath, owner.AccessToken, nil); g.Status != http.StatusOK || json.Unmarshal(g.Body, &got) != nil ||
		got.Receivable == nil || got.Receivable.OutstandingPaise != 26700 || got.Receivable.WrittenOffPaise != 54500 || got.Receivable.BilledPaise != 106200 {
		t.Fatalf("the order's receivable: %d %s, want outstanding 26700, written off 54500 of 106200", g.Status, g.Body)
	}
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	hosttest.WantCode(t, "a rep cannot write off", f.AuthedJSON(t, http.MethodPost, orderPath+"/write-offs", f.LoginToken(t, rep.Email, rep.Password),
		ordersports.PostWriteOffRequest{AmountPaise: 1, Reason: "x"}), http.StatusForbidden, "")
}
