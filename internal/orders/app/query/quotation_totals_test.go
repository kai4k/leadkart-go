package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// RW2-1: a quotation carries its totals, computed by the one rule the order uses (ADR 0061: tax per
// line, integer division), so the quote a customer accepts shows the number the order and the invoice
// will carry; the web no longer adds the lines up.
func TestQuotationView_CarriesTheOrdersTotals(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{
		// 3 x 333 = 999 at 12%: 119.88 -> 119 (per line, floored)
		{ProductID: "0190a000-0000-7000-8000-0000000000p1", SKU: "A", Description: "a", Quantity: 3, UnitMrpPaise: 400, UnitSalePaise: 333, GstRateBps: 1200},
		// 1 x 1001 at 5%: 50.05 -> 50
		{ProductID: "0190a000-0000-7000-8000-0000000000p2", SKU: "B", Description: "b", Quantity: 1, UnitMrpPaise: 1100, UnitSalePaise: 1001, GstRateBps: 500},
	}
	q, err := quotation.New(quotation.NewInput{
		ID: "0190a000-0000-7000-8000-0000000000q1", TenantID: scopeTenant, CustomerLeadID: "0190a000-0000-7000-8000-0000000000a1",
		InitialItems: items, CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC), NumberSeq: 1,
	})
	require.NoError(t, err)
	v := query.QuotationViewOf(q)
	require.Equal(t, int64(2000), v.SubtotalPaise)
	require.Equal(t, int64(169), v.TaxPaise, "119 + 50: each line floored, never the sum")
	require.Equal(t, int64(2169), v.GrandTotalPaise)
	sub, tax, grand := quotation.Totals(items)
	require.Equal(t, [3]int64{v.SubtotalPaise, v.TaxPaise, v.GrandTotalPaise}, [3]int64{sub, tax, grand}, "the view and the order's rule agree")
}
