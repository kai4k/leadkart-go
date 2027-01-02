package goodsreceipt_test

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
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
	return goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: memberid.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), SupplierRef: "CH-991",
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
		"paid units without a rate":  func(l *goodsreceipt.LineInput) { l.RatePaise = 0 },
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

// free and rejected units are not paid for, so a line with no paid unit needs no rate
func TestNew_AFreeOnlyLineNeedsNoRate(t *testing.T) {
	t.Parallel()
	l := medicine()
	l.ReceivedQty, l.RatePaise = 0, 0
	_, err := goodsreceipt.New(input(l))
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
	require.NoError(t, g.Confirm([]goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: "batch-1"}}, now), "only a received receipt is billed")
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

func carton() goodsreceipt.LineInput {
	return goodsreceipt.LineInput{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), ReceivedQty: 500, RatePaise: 200}
}

// A receipt is Pending exactly when a product line takes units in (Inventory must say yes); otherwise it is
// Received at once: materials only, or every product unit rejected (design X4E §3).
func TestGoodsReceipt_StatusFollowsTheLines(t *testing.T) {
	t.Parallel()
	rejected := medicine()
	rejected.ReceivedQty, rejected.FreeQty = 0, 0
	freeOnly := medicine()
	freeOnly.ReceivedQty, freeOnly.RejectedQty = 0, 0
	for name, tc := range map[string]struct {
		lines []goodsreceipt.LineInput
		want  goodsreceipt.Status
	}{
		"a medicine taking units":       {[]goodsreceipt.LineInput{medicine()}, goodsreceipt.StatusPending},
		"a medicine and a material":     {[]goodsreceipt.LineInput{carton(), medicine()}, goodsreceipt.StatusPending},
		"free units only still come in": {[]goodsreceipt.LineInput{freeOnly}, goodsreceipt.StatusPending},
		"materials only":                {[]goodsreceipt.LineInput{carton()}, goodsreceipt.StatusReceived},
		"every medicine unit rejected":  {[]goodsreceipt.LineInput{rejected}, goodsreceipt.StatusReceived},
	} {
		in := input(tc.lines...)
		// a receipt without an order names no order line, whichever the kind
		g, err := goodsreceipt.New(in)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, g.Status(), name)
		evs := g.PullEvents()
		require.Len(t, evs, 1, name)
		if tc.want == goodsreceipt.StatusPending {
			rec, ok := evs[0].(goodsreceipt.Recorded)
			require.True(t, ok, name)
			require.NotEmpty(t, rec.Lines, name)
			for _, l := range rec.Lines {
				require.Positive(t, l.Quantity, "%s: only a line that takes units is asked of Inventory", name)
			}
		} else {
			require.IsType(t, goodsreceipt.Received{}, evs[0], name)
		}
	}
}

func TestGoodsReceipt_RecordedCarriesTheProductLinesAsInventoryTakesThem(t *testing.T) {
	t.Parallel()
	m := medicine()
	m.ManufacturerName, m.ManufacturingLicenceNumber = "Sun Remedies", "MFG/KA/123"
	g, err := goodsreceipt.New(input(carton(), m))
	require.NoError(t, err)
	rec := g.PullEvents()[0].(goodsreceipt.Recorded)
	require.Len(t, rec.Lines, 1, "the material line is not asked of Inventory")
	l := rec.Lines[0]
	require.Equal(t, 2, l.LineNo)
	require.EqualValues(t, 125, l.Quantity, "accepted plus free, never the rejected")
	require.EqualValues(t, 4000, l.LandedRatePaise)
	require.Equal(t, "Sun Remedies", l.ManufacturerName)
	require.Equal(t, "MFG/KA/123", l.ManufacturingLicenceNumber)
	require.Equal(t, g.CreatedBy(), rec.RecordedBy)
	require.EqualValues(t, 1, rec.NumberSeq)
}

func pending(t *testing.T) *goodsreceipt.GoodsReceipt {
	t.Helper()
	g, err := goodsreceipt.New(input(carton(), medicine()))
	require.NoError(t, err)
	g.PullEvents()
	return g
}

func TestGoodsReceipt_ConfirmAndFailOnlyFromPending(t *testing.T) {
	t.Parallel()
	batch := ids.NewV7().String()
	confirm := []goodsreceipt.BatchOfLine{{LineNo: 2, BatchID: batch}}
	failure := goodsreceipt.Failure{Code: goodsreceipt.FailureBatchMismatch, LineNo: 2}

	t.Run("confirm attaches the batches and receives", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.NoError(t, g.Confirm(confirm, now))
		require.Equal(t, goodsreceipt.StatusReceived, g.Status())
		require.Equal(t, batch, g.Lines()[1].BatchID)
		require.IsType(t, goodsreceipt.Received{}, g.PullEvents()[0])
		require.ErrorIs(t, g.Confirm(confirm, now), goodsreceipt.ErrNotPending)
		require.ErrorIs(t, g.Fail(failure, now), goodsreceipt.ErrNotPending, "a received receipt never fails")
		require.ErrorIs(t, g.Resend(now), goodsreceipt.ErrNotPending)
	})
	t.Run("confirm refuses a batch for a line that takes no units", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.ErrorIs(t, g.Confirm([]goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: batch}}, now), goodsreceipt.ErrInvalid)
		require.ErrorIs(t, g.Confirm(nil, now), goodsreceipt.ErrInvalid, "a line taking units needs its batch")
		require.Equal(t, goodsreceipt.StatusPending, g.Status(), "a refused confirmation changes nothing")
		require.Empty(t, g.PullEvents())
	})
	t.Run("fail keeps the number, records the reason and has nothing to bill", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.NoError(t, g.Fail(goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}, now))
		require.Equal(t, goodsreceipt.StatusFailed, g.Status())
		require.Equal(t, goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}, g.Failure())
		require.Equal(t, now.UTC(), g.FailedAt())
		require.Equal(t, goodsreceipt.NothingToBill, g.Billing())
		require.EqualValues(t, 1, g.NumberSeq())
		f, ok := g.PullEvents()[0].(goodsreceipt.Failed)
		require.True(t, ok)
		require.Equal(t, g.CreatedBy(), f.RequestedBy)
		require.ErrorIs(t, g.Fail(failure, now), goodsreceipt.ErrNotPending)
		require.ErrorIs(t, g.Confirm(confirm, now), goodsreceipt.ErrNotPending, "a failed receipt is final")
		require.ErrorIs(t, g.Resend(now), goodsreceipt.ErrNotPending)
	})
	t.Run("fail refuses a code outside the closed list", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.ErrorIs(t, g.Fail(goodsreceipt.Failure{Code: "whatever", LineNo: 2}, now), goodsreceipt.ErrInvalid)
		require.Equal(t, goodsreceipt.StatusPending, g.Status())
	})
	t.Run("resend asks again with the same request and restarts the stall clock", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		first := g.PullEvents()
		require.Empty(t, first)
		later := now.Add(10 * time.Minute)
		require.NoError(t, g.Resend(later))
		require.Equal(t, later, g.RequestedAt())
		rec, ok := g.PullEvents()[0].(goodsreceipt.Recorded)
		require.True(t, ok)
		require.Len(t, rec.Lines, 1)
	})
}

func TestGoodsReceipt_UnapplyBilling_BackToUnbilledOrPartBilled(t *testing.T) {
	t.Parallel()
	g := received(t, false, true)
	first, second := ids.NewV7().String(), ids.NewV7().String()
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now))
	require.NoError(t, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 10}}, now))
	g.PullEvents()

	changed, err := g.UnapplyBilling(first, []goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.PartBilled, g.Billing())
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)
	require.Equal(t, []string{first}, g.ReleasedBills())
	require.Equal(t, first, oneEvent[goodsreceipt.BillingReversed](t, g).BillID)

	version := g.Version()
	changed, err = g.UnapplyBilling(first, []goodsreceipt.BillQty{{LineNo: 1, Qty: 60}}, now)
	require.NoError(t, err)
	require.False(t, changed, "a replay lowers nothing")
	require.Equal(t, version, g.Version())
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)

	_, err = g.UnapplyBilling(second, []goodsreceipt.BillQty{{LineNo: 1, Qty: 11}}, now)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid)
	require.EqualValues(t, 10, g.Lines()[0].BilledQty)

	changed, err = g.UnapplyBilling(second, []goodsreceipt.BillQty{{LineNo: 1, Qty: 10}}, now)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, goodsreceipt.Unbilled, g.Billing())
}
