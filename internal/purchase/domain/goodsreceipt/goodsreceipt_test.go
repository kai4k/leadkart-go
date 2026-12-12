package goodsreceipt_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

var (
	now    = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	mfg    = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	expiry = time.Date(2028, 8, 31, 0, 0, 0, 0, time.UTC)
)

func medicine() goodsreceipt.LineInput {
	return goodsreceipt.LineInput{Kind: goodsreceipt.LineProduct, ItemID: ids.NewV7().String(), BatchNumber: " B-77 ",
		MfgDate: mfg, ExpiryDate: expiry, MRPPaise: 12000, RatePaise: 5000, ReceivedQty: 100, FreeQty: 25, RejectedQty: 3, GSTRateBps: 500}
}

func input(lines ...goodsreceipt.LineInput) goodsreceipt.NewInput {
	return goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: membership.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), SupplierRef: "CH-991",
		ReceivedOn: now, Lines: lines, Now: now}
}

func TestNew_MedicineLineCarriesItsBatchFacts(t *testing.T) {
	t.Parallel()
	g, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	l := g.Lines()[0]
	require.Equal(t, "B-77", l.BatchNumber)
	require.Equal(t, goodsreceipt.Unbilled, g.Billing())
	// scheme stock is costed at rate x qty / (qty + free): 5000 x 100 / 125 = 4000
	require.EqualValues(t, 4000, l.LandedRatePaise())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*goodsreceipt.LineInput){
		"no batch number":            func(l *goodsreceipt.LineInput) { l.BatchNumber = "" },
		"expiry not a month end":     func(l *goodsreceipt.LineInput) { l.ExpiryDate = time.Date(2028, 8, 15, 0, 0, 0, 0, time.UTC) },
		"expiry before manufacture":  func(l *goodsreceipt.LineInput) { l.ExpiryDate = time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC) },
		"no dates":                   func(l *goodsreceipt.LineInput) { l.MfgDate, l.ExpiryDate = time.Time{}, time.Time{} },
		"nothing received":           func(l *goodsreceipt.LineInput) { l.ReceivedQty, l.FreeQty, l.RejectedQty = 0, 0, 0 },
		"negative rejected quantity": func(l *goodsreceipt.LineInput) { l.RejectedQty = -1 },
	} {
		l := medicine()
		mutate(&l)
		_, err := goodsreceipt.New(input(l))
		require.ErrorIs(t, err, goodsreceipt.ErrInvalid, name)
	}
	_, err := goodsreceipt.New(input())
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid, "a receipt without lines")
}

func TestNew_AgainstAnOrderNamesTheOrderLine(t *testing.T) {
	t.Parallel()
	in := input(medicine())
	in.PurchaseOrderID = ids.NewV7().String()
	_, err := goodsreceipt.New(in)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid)
	in.Lines[0].POLineNo = 1
	_, err = goodsreceipt.New(in)
	require.NoError(t, err)
}

func TestMaterialLineNeedsNoBatch(t *testing.T) {
	t.Parallel()
	l := goodsreceipt.LineInput{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), ReceivedQty: 500, RatePaise: 200}
	g, err := goodsreceipt.New(input(l))
	require.NoError(t, err)
	require.EqualValues(t, 200, g.Lines()[0].LandedRatePaise())
}

func TestApplyBilling(t *testing.T) {
	t.Parallel()
	g, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	g.PullEvents()
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now))
	require.Equal(t, goodsreceipt.PartBilled, g.Billing())
	require.EqualValues(t, 40, g.Lines()[0].Unbilled())
	require.ErrorIs(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 41}}, now), goodsreceipt.ErrOverBilled)
	require.EqualValues(t, 60, g.Lines()[0].BilledQty, "a refused bill changes nothing")
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 40}}, now))
	require.Equal(t, goodsreceipt.FullyBilled, g.Billing())
	require.ErrorIs(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 2, Qty: 1}}, now), goodsreceipt.ErrInvalid)
	require.Len(t, g.PullEvents(), 2)
}

func TestAttachBatch(t *testing.T) {
	t.Parallel()
	g, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	b := ids.NewV7().String()
	g.AttachBatch(1, b)
	g.AttachBatch(9, "ignored")
	require.Equal(t, b, g.Lines()[0].BatchID)
}

// PUR-I7: one delivery is keyed by the supplier's challan (normalised) and each delivered line (the order
// line and batch, or the item and batch); the same key twice on one receipt is refused.
func TestLineKeysAndRefKey(t *testing.T) {
	t.Parallel()
	require.Equal(t, goodsreceipt.RefKey("ch/118"), goodsreceipt.RefKey("CH-118"))
	po := ids.NewV7().String()
	require.Equal(t, "po:"+po+":2:B77", goodsreceipt.LineKey(po, 2, goodsreceipt.LineProduct, "x", " b-77 "))
	item := ids.NewV7().String()
	require.Equal(t, "item:material:"+item+":", goodsreceipt.LineKey("", 0, goodsreceipt.LineMaterial, item, ""))

	g, err := goodsreceipt.New(input(medicine()))
	require.NoError(t, err)
	require.Len(t, g.LineKeys(), 1)

	m := medicine()
	_, err = goodsreceipt.New(input(m, m))
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid, "the same batch twice on one receipt")
	in := input(medicine())
	in.SupplierRef = "///"
	_, err = goodsreceipt.New(in)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid, "a challan number with no letter or digit has no key")
}

// PUR-M8: a receipt without an order names no order line; a receipt of rejected units only has nothing to bill.
func TestNew_OrderLessAndAllRejected(t *testing.T) {
	t.Parallel()
	l := medicine()
	l.POLineNo = 3
	_, err := goodsreceipt.New(input(l))
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid, "an order line on a receipt without an order")

	r := medicine()
	r.ReceivedQty, r.FreeQty = 0, 0
	g, err := goodsreceipt.New(input(r))
	require.NoError(t, err)
	require.Equal(t, goodsreceipt.NothingToBill, g.Billing())
}
