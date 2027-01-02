package purchaseorder_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func lines() []purchaseorder.LineInput {
	return []purchaseorder.LineInput{
		{Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 100, FreeQty: 10, RatePaise: 5000, GSTRateBps: 500, TaxPaise: 25000},
		{Kind: purchaseorder.LineMaterial, ItemID: ids.NewV7().String(), OrderedQty: 500, RatePaise: 200, GSTRateBps: 1800, TaxPaise: 18000},
	}
}

func draft(t *testing.T) *purchaseorder.PurchaseOrder {
	t.Helper()
	po, err := purchaseorder.New(purchaseorder.NewInput{ID: purchaseorder.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		NumberSeq: 1, Actor: memberid.ID(ids.NewV7().String()), Now: now,
		Details: purchaseorder.Details{SupplierID: ids.NewV7().String(), Lines: lines()}})
	require.NoError(t, err)
	return po
}

func TestNew_TotalsAndNumbering(t *testing.T) {
	t.Parallel()
	po := draft(t)
	require.Equal(t, purchaseorder.StateDraft, po.State())
	require.Len(t, po.Lines(), 2)
	require.Equal(t, 2, po.Lines()[1].LineNo)
	// 100 x 50.00 = 5000.00 + 5% = 5250.00; 500 x 2.00 = 1000.00 + 18% = 1180.00 (the free units cost nothing)
	require.EqualValues(t, 525000+118000, po.Total())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	in := purchaseorder.NewInput{ID: purchaseorder.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		NumberSeq: 1, Actor: memberid.ID(ids.NewV7().String()), Now: now,
		Details: purchaseorder.Details{SupplierID: ids.NewV7().String()}}
	_, err := purchaseorder.New(in)
	require.ErrorIs(t, err, purchaseorder.ErrInvalid, "a PO without lines")
	in.Details.Lines = []purchaseorder.LineInput{{Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 0, RatePaise: 1}}
	_, err = purchaseorder.New(in)
	require.ErrorIs(t, err, purchaseorder.ErrInvalid, "zero quantity")
	in.Details.Lines = []purchaseorder.LineInput{{Kind: "gift", ItemID: ids.NewV7().String(), OrderedQty: 1}}
	_, err = purchaseorder.New(in)
	require.ErrorIs(t, err, purchaseorder.ErrInvalid, "unknown kind")
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	po := draft(t)
	require.ErrorIs(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 1}}, 0, now), purchaseorder.ErrNotReceivable, "a draft takes no goods")
	require.NoError(t, po.Edit(purchaseorder.Details{SupplierID: po.SupplierID(), Lines: lines()[:1]}, now))
	require.Len(t, po.Lines(), 1)
	require.NoError(t, po.Place(company.Parties{}, now))
	require.ErrorIs(t, po.Place(company.Parties{}, now), purchaseorder.ErrInvalidTransition)
	require.ErrorIs(t, po.Edit(purchaseorder.Details{SupplierID: po.SupplierID(), Lines: lines()}, now), purchaseorder.ErrInvalidTransition, "a placed order is not edited")
	require.ErrorIs(t, po.Cancel(" ", company.Parties{}, now), purchaseorder.ErrInvalid, "a reason is required")
	require.NoError(t, po.Cancel("ordered twice", company.Parties{}, now))
	require.Equal(t, purchaseorder.StateCancelled, po.State())
	require.ErrorIs(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 1}}, 0, now), purchaseorder.ErrNotReceivable, "a cancelled order takes no goods")
	require.ErrorIs(t, po.Place(company.Parties{}, now), purchaseorder.ErrInvalidTransition)
}

func TestApplyReceipt_PartThenFull(t *testing.T) {
	t.Parallel()
	po := draft(t)
	require.NoError(t, po.Place(company.Parties{}, now))
	require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 60, Free: 6}}, 0, now))
	require.Equal(t, purchaseorder.StatePartReceived, po.State())
	require.ErrorIs(t, po.Cancel("too late", company.Parties{}, now), purchaseorder.ErrInvalidTransition, "a part-received order is short-closed, not cancelled")
	require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 40, Free: 4}, {LineNo: 2, Qty: 500}}, 0, now))
	require.Equal(t, purchaseorder.StateReceived, po.State())
	l, ok := po.Line(1)
	require.True(t, ok)
	require.EqualValues(t, 100, l.ReceivedQty)
	require.EqualValues(t, 10, l.ReceivedFreeQty)
}

func TestApplyReceipt_OverReceiptGuard(t *testing.T) {
	t.Parallel()
	po := draft(t)
	require.NoError(t, po.Place(company.Parties{}, now))
	err := po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 101, Free: 10}}, 0, now)
	require.ErrorIs(t, err, purchaseorder.ErrOverReceipt)
	l, _ := po.Line(1)
	require.Zero(t, l.ReceivedQty, "a refused receipt changes nothing")
	require.Equal(t, purchaseorder.StatePlaced, po.State())
	// 5% excess is tolerated when the company allows it: 100 ordered, 105 fits
	require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 105, Free: 10}}, 500, now))
	require.ErrorIs(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 9, Qty: 1}}, 0, now), purchaseorder.ErrInvalid)
}

// PUR-I3: paid and free units are capped apart, so scheme units never come in (and get billed) as paid ones.
func TestApplyReceipt_PaidAndFreeCappedApart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		qty, free int64
		ok        bool
	}{
		"the order exactly":                       {100, 10, true},
		"free units booked as paid":               {110, 0, false},
		"one paid unit over the order":            {101, 9, false},
		"paid units hidden in the scheme":         {90, 20, false},
		"fewer free units than the scheme offers": {100, 5, true},
	} {
		po := draft(t)
		require.NoError(t, po.Place(company.Parties{}, now))
		err := po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: tc.qty, Free: tc.free}}, 0, now)
		if tc.ok {
			require.NoError(t, err, name)
			continue
		}
		require.ErrorIs(t, err, purchaseorder.ErrOverReceipt, name)
	}
	// the tolerance applies to each cap on its own: 5% of 10 free is 0 extra units
	po := draft(t)
	require.NoError(t, po.Place(company.Parties{}, now))
	require.ErrorIs(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 100, Free: 11}}, 500, now), purchaseorder.ErrOverReceipt)
}

// PUR-M7: a line's quantity and rate are bounded so quantity × rate × GST never overflows; its tax (worked
// out by common/gsttax in the app layer) is at most 40% of the line (GST 2.0's highest slab).
func TestNew_BoundsQuantityAndRate(t *testing.T) {
	t.Parallel()
	for name, l := range map[string]purchaseorder.LineInput{
		"tax over 40%":            {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100, TaxPaise: 41},
		"negative tax":            {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100, TaxPaise: -1},
		"a retired slab (12%)":    {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100, GSTRateBps: 1200, TaxPaise: 12},
		"quantity over the bound": {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 10_000_001, RatePaise: 1},
		"free over the bound":     {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1, FreeQty: 10_000_001, RatePaise: 1},
		"no rate":                 {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1},
		"rate over the bound":     {Kind: purchaseorder.LineProduct, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100_000_001},
	} {
		_, err := purchaseorder.New(purchaseorder.NewInput{ID: purchaseorder.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
			NumberSeq: 1, Actor: memberid.ID(ids.NewV7().String()), Now: now,
			Details: purchaseorder.Details{SupplierID: ids.NewV7().String(), Lines: []purchaseorder.LineInput{l}}})
		require.ErrorIs(t, err, purchaseorder.ErrInvalid, name)
	}
}

func TestShortClose(t *testing.T) {
	t.Parallel()
	po := draft(t)
	require.ErrorIs(t, po.ShortClose("x", now), purchaseorder.ErrInvalidTransition, "a draft is cancelled, not short-closed")
	require.NoError(t, po.Place(company.Parties{}, now))
	require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 10}}, 0, now))
	require.ErrorIs(t, po.ShortClose(" ", now), purchaseorder.ErrInvalid, "a reason is required")
	require.NoError(t, po.ShortClose("supplier out of stock", now))
	require.Equal(t, purchaseorder.StateShortClosed, po.State())
	require.False(t, po.State().Receivable())
}

// ReverseReceipt is the compensation of a failed goods receipt: it takes the receipt's quantities off again and
// recomputes the state from what is left, whatever state the order has moved to meanwhile (design X4E §3).
func TestPurchaseOrder_ReverseReceiptNeverRefuses(t *testing.T) {
	t.Parallel()
	full := []purchaseorder.LineReceipt{{LineNo: 1, Qty: 100, Free: 10}, {LineNo: 2, Qty: 500}}
	receipt := ids.NewV7().String()
	placed := func(t *testing.T) *purchaseorder.PurchaseOrder {
		t.Helper()
		po := draft(t)
		require.NoError(t, po.Place(company.Parties{}, now))
		return po
	}

	t.Run("a fully received order is placed again", func(t *testing.T) {
		t.Parallel()
		po := placed(t)
		require.NoError(t, po.ApplyReceipt(full, 0, now))
		require.Equal(t, purchaseorder.StateReceived, po.State())
		po.PullEvents()
		require.NoError(t, po.ReverseReceipt(receipt, full, now))
		require.Equal(t, purchaseorder.StatePlaced, po.State())
		for _, l := range po.Lines() {
			require.Zero(t, l.ReceivedQty)
			require.Zero(t, l.ReceivedFreeQty)
		}
		evs := po.PullEvents()
		require.Len(t, evs, 1)
		rr, ok := evs[0].(purchaseorder.ReceiptReversed)
		require.True(t, ok)
		require.Equal(t, receipt, rr.ReceiptID)
		require.Equal(t, po.ID(), rr.OrderID)
	})
	t.Run("an earlier receipt keeps the order part received", func(t *testing.T) {
		t.Parallel()
		po := placed(t)
		require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 40}}, 0, now))
		require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 60, Free: 10}, {LineNo: 2, Qty: 500}}, 0, now))
		require.NoError(t, po.ReverseReceipt(receipt, []purchaseorder.LineReceipt{{LineNo: 1, Qty: 60, Free: 10}, {LineNo: 2, Qty: 500}}, now))
		require.Equal(t, purchaseorder.StatePartReceived, po.State())
		require.EqualValues(t, 40, po.Lines()[0].ReceivedQty)
	})
	t.Run("after a short-close the quantities come back and the state stays closed", func(t *testing.T) {
		t.Parallel()
		po := placed(t)
		require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 10}}, 0, now))
		require.NoError(t, po.ShortClose("supplier out of stock", now))
		require.NoError(t, po.ReverseReceipt(receipt, []purchaseorder.LineReceipt{{LineNo: 1, Qty: 10}}, now))
		require.Equal(t, purchaseorder.StateShortClosed, po.State())
		require.Zero(t, po.Lines()[0].ReceivedQty)
	})
	t.Run("a line that is not on the order or holds less is skipped or floored, never refused", func(t *testing.T) {
		t.Parallel()
		po := placed(t)
		require.NoError(t, po.ApplyReceipt([]purchaseorder.LineReceipt{{LineNo: 1, Qty: 5}}, 0, now))
		require.NoError(t, po.ReverseReceipt(receipt, []purchaseorder.LineReceipt{{LineNo: 1, Qty: 50, Free: 3}, {LineNo: 9, Qty: 1}}, now))
		require.Zero(t, po.Lines()[0].ReceivedQty)
		require.Zero(t, po.Lines()[0].ReceivedFreeQty)
		require.Equal(t, purchaseorder.StatePlaced, po.State())
	})
}
