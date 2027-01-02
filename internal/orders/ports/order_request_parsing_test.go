package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/orders/app"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// Apply credit plan 2 T12: the 409 credit_hold body answers the credit to apply the exposure is net of and the overdue
// part is covered by, beside the reasons, the exposure and the limit.
func TestMapOrderMutation_CreditHoldAnswersTheCreditToApply(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, fmt.Errorf("confirm: %w", &command.CreditHoldError{
		Reasons: []customeraccount.Reason{customeraccount.ReasonOverdue}, ExposurePaise: 10_000, LimitPaise: 0, CreditToApplyPaise: 50_000,
	}), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "credit_hold", body["error"])
	require.Equal(t, []any{"overdue"}, body["reasons"])
	require.EqualValues(t, 10_000, body["exposure_paise"])
	require.EqualValues(t, 0, body["limit_paise"])
	require.EqualValues(t, 50_000, body["credit_to_apply_paise"])
}

// Apply credit plan 2 T12: the single account read answers the credit to apply beside the net exposure.
func TestCustomerAccountToDto_AnswersTheCreditToApply(t *testing.T) {
	t.Parallel()
	acc, err := customeraccount.NewAccount("t1", "l1")
	require.NoError(t, err)

	got := customerAccountToDto(query.CustomerAccountView{Account: acc, ExposurePaise: -20_000, CreditToApplyPaise: 50_000})

	require.Equal(t, int64(50_000), got.CreditToApplyPaise)
	require.Equal(t, int64(-20_000), got.ExposurePaise)
}

// X4E-3: cancelling an order a dispatch attempt holds is 409 order_dispatch_in_progress, not the generic
// invalid_state_transition.
func TestMapOrderMutation_CancelWhileDispatchingIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/cancel", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("orders cancel_order: %w", order.ErrDispatchInProgress), "cancel order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "order_dispatch_in_progress")
}

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"quotationId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseQuotationID(w, r)
			return string(id), ok
		}, "quotationId"},
		{"orderId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseOrderID(w, r)
			return string(id), ok
		}, "orderId"},
		{"openingReceivableId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseOpeningReceivableID(w, r)
			return string(id), ok
		}, "openingReceivableId"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

// Apply credit plan 2 T8: a confirm while the stock of a return to quotation is still being released is 409
// order_stock_release_pending.
func TestMapOrderMutation_ConfirmWhileTheStockIsReleasedIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("confirm: %w", order.ErrStockReleasePending), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_stock_release_pending"`)
}

// Apply credit plan 2 T9: a confirm of a token_paid order whose token money is gone (its receipt cancelled, its cheque
// line returned, the order's own step still on its way) is 409 order_token_withdrawn.
func TestMapOrderMutation_ConfirmOfAWithdrawnTokenIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("confirm: %w: receipt r", order.ErrTokenWithdrawn), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_token_withdrawn"`)
}

// The manual invoice of an order that is not packed any more (sent back to quotation) is 409 order_not_packed.
func TestAutoInvoice_AcksAnOrderNoLongerPacked_ManualRouteIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/invoice", nil)

	mapInvoiceOrder(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("orders invoice_order: %w: the order is quotation_approved", order.ErrNotPacked))

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_not_packed"`)
}

// Free units show at zero value; only discount_equivalent prints them as a discount.
func TestViewItemsToDto_SchemeValuation(t *testing.T) {
	t.Parallel()
	line := query.LineItemView{Quantity: 10, FreeQuantity: 1, UnitSalePaise: 500, SchemeValuation: commercepolicy.SchemeDiscountEquivalent}
	got := viewItemsToDto([]query.LineItemView{line})[0]
	require.Equal(t, int32(11), got.DisplayQuantity)
	require.Equal(t, int64(500), got.SchemeDiscountPaise)
	line.SchemeValuation = ""
	got = viewItemsToDto([]query.LineItemView{line})[0]
	require.Zero(t, got.DisplayQuantity)
	require.Zero(t, got.SchemeDiscountPaise)
}

func TestMapOrderMutation_AdvanceNotMetAnswersTheAmounts(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("confirm: %w", &order.AdvanceNotMetError{RequiredPaise: 30_000, PaidPaise: 25_000}), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "advance_not_met", body["error"])
	require.EqualValues(t, 30_000, body["required_paise"])
	require.EqualValues(t, 25_000, body["paid_paise"])
}

// ADR 0075: the tier is the permission on the caller's roles, read per resource: the order permissions
// widen orders only, the quotation permissions widen quotations only.
func TestOrderAndQuotationScope_AreTheirOwnPermissions(t *testing.T) {
	t.Parallel()
	const tid, me = "0190a000-0000-7000-8000-000000000001", "0190a000-0000-7000-8000-0000000000aa"
	p := permission.IdentityPermissions.Orders
	for name, tc := range map[string]struct {
		perms                []string
		ordersAll, quotesAll bool
	}{
		"neither is own":      {nil, false, false},
		"orders.read_all":     {[]string{p.Orders.ReadAll}, true, false},
		"quotations.read_all": {[]string{p.Quotations.ReadAll}, false, true},
	} {
		ctx := authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tid, MembershipID: me, Permissions: tc.perms})
		ctx = tenancy.WithID(ctx, tenancy.ID(tid))
		o, err := orderScope(ctx, app.Application{LeadTeam: noTeam{}})
		require.NoError(t, err, name)
		q, err := quotationScope(ctx, app.Application{LeadTeam: noTeam{}})
		require.NoError(t, err, name)
		require.Equal(t, tc.ordersAll, o.Unrestricted(), name)
		require.Equal(t, tc.quotesAll, q.Unrestricted(), name)
		require.True(t, o.Allows(me), name)
	}
}

func TestWriteStockRefusal_PackAndRetryCodes(t *testing.T) {
	t.Parallel()
	for code, err := range map[string]error{"order_stock_not_held": order.ErrStockNotHeld, "order_stock_not_short": order.ErrStockNotShort} {
		rec := httptest.NewRecorder()
		require.True(t, writeStockRefusal(rec, fmt.Errorf("pack: %w", err)), code)
		require.Equal(t, http.StatusConflict, rec.Code, code)
		require.Contains(t, rec.Body.String(), `"`+code+`"`)
	}
}

// Every write on an order or quotation outside the caller's lead scope answers like a record that does not exist,
// before any body check, and no command runs: the app has none (ADR 0076 W1, W3, W8).
func TestOrdersHTTP_WritesOutsideTheLeadScopeAreNotFound(t *testing.T) {
	t.Parallel()
	tid, lead := tenancy.ID(uuid.NewString()), uuid.NewString()
	orderID, quoteID := uuid.NewString(), uuid.NewString()
	items := []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Description: "d", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100, GstRateBps: 500}}
	quotes, orders := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository()
	quo, err := quotation.New(quotation.NewInput{
		NumberSeq: 1, ID: quotation.ID(quoteID), TenantID: tid, CustomerLeadID: quotation.CustomerLeadID(lead),
		InitialItems: items, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa", Now: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, quotes.Add(t.Context(), quo))
	ord, err := order.New(order.NewInput{
		NumberSeq: 1, ID: order.ID(orderID), TenantID: tid, ApprovedQuotationID: quotation.ID(quoteID), CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems: items, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa", Now: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), ord))

	leads := oneLead{id: lead} // assigned to nobody, so only a whole-company scope sees it
	a := app.Application{Leads: leads, LeadTeam: noTeam{}, Queries: app.Queries{
		GetOrder:     query.NewGetOrderHandler(orders, leads),
		GetQuotation: query.NewGetQuotationHandler(quotes, leads),
		// the credit note write probes scope through the invoice read, which refuses before it loads anything
		GetInvoiceByOrder: query.NewGetInvoiceByOrderHandler(orders, invoicetest.NewFakeRepository(), struct{ query.CreditNoteLoader }{}, leads),
	}}
	p := permission.IdentityPermissions.Orders
	rep := []string{p.Orders.Manage, p.Quotations.Manage, p.Payments.Record}
	post := func(path, body string) *httptest.ResponseRecorder {
		return routedAs(t, a, tid, rep, http.MethodPost, path, body)
	}

	cases := []struct{ path, body, known, code string }{
		{"quotations/%s/revise", `{"items":[]}`, quoteID, "quotation_not_found"},
		{"quotations/%s/approve", ``, quoteID, "quotation_not_found"},
		{"quotations/%s/reject", `{"reason":"no"}`, quoteID, "quotation_not_found"},
		{"quotations/%s/reject", `{}`, quoteID, "quotation_not_found"},
		{"orders/%s/confirm", ``, orderID, "order_not_found"},
		{"orders/%s/pack", `{"carrier_name":"c","box_count":1,"weight_grams":1}`, orderID, "order_not_found"},
		{"orders/%s/invoice", ``, orderID, "order_not_found"},
		{"orders/%s/cancel", `{}`, orderID, "order_not_found"},
		{"orders/%s/cancel", `{"reason":"no","refund":{"method":"upi","refunded_on":"15-12-2026"}}`, orderID, "order_not_found"},
		{"orders/%s/complete", ``, orderID, "order_not_found"},
		{"orders/%s/payments", `{"kind":"refund","method":"upi","amount_paise":100}`, orderID, "order_not_found"},
		{"orders/%s/credit-notes", `{"reason":"r","lines":[{"line":0,"taxable_value_paise":1}]}`, orderID, "order_not_found"},
		{"orders/%s/shortage-choices", `{"choice":"refuse"}`, orderID, "order_not_found"},
	}
	for _, tc := range cases {
		out := post("/api/v1/orders/"+fmt.Sprintf(tc.path, tc.known), tc.body)
		unknown := post("/api/v1/orders/"+fmt.Sprintf(tc.path, uuid.NewString()), tc.body)
		require.Equal(t, http.StatusNotFound, out.Code, "%s: %s", tc.path, out.Body)
		require.Contains(t, out.Body.String(), tc.code, tc.path)
		require.Equal(t, unknown.Body.String(), out.Body.String(), tc.path)
	}

	// a quotation is created only on a lead in scope; an unknown lead is not found even for the whole-company scope
	create := func(perms []string, lead string) *httptest.ResponseRecorder {
		return routedAs(t, a, tid, perms, http.MethodPost, "/api/v1/orders/quotations", fmt.Sprintf(`{"customer_lead_id":%q,"items":[]}`, lead))
	}
	out, unknown := create(rep, lead), create(rep, uuid.NewString())
	all := create([]string{p.Quotations.Manage, p.Quotations.ReadAll}, uuid.NewString())
	require.Equal(t, http.StatusNotFound, out.Code, out.Body.String())
	require.Contains(t, out.Body.String(), "lead_not_found")
	require.Equal(t, unknown.Body.String(), out.Body.String())
	require.Equal(t, unknown.Body.String(), all.Body.String())

	// in scope the body checks answer
	for path, perm := range map[string][]string{
		"orders/" + orderID + "/cancel":     {p.Orders.Manage, p.Orders.ReadAll},
		"quotations/" + quoteID + "/reject": {p.Quotations.Manage, p.Quotations.ReadAll},
	} {
		rec := routedAs(t, a, tid, perm, http.MethodPost, "/api/v1/orders/"+path, `{}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", path, rec.Body)
		require.Contains(t, rec.Body.String(), "reason_required", path)
	}
}
