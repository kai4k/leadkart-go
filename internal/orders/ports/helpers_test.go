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

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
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
