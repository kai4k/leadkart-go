package purchaseorder_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// One event per fact: each step of a purchase order's life records its own event type.
func TestPurchaseOrder_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	placed := func(t *testing.T) *purchaseorder.PurchaseOrder {
		po := draft(t)
		require.NoError(t, po.Place(now))
		po.PullEvents()
		return po
	}
	full := []purchaseorder.LineReceipt{{LineNo: 1, Qty: 100, Free: 10}, {LineNo: 2, Qty: 500}}
	for _, tc := range []struct {
		name string
		po   func(t *testing.T) *purchaseorder.PurchaseOrder
		step func(*purchaseorder.PurchaseOrder) error
		want purchaseorder.Event
	}{
		{"edit", draft,
			func(po *purchaseorder.PurchaseOrder) error {
				return po.Edit(purchaseorder.Details{SupplierID: po.SupplierID(), Lines: lines()[:1]}, now)
			}, purchaseorder.Edited{}},
		{"place", draft,
			func(po *purchaseorder.PurchaseOrder) error { return po.Place(now) }, purchaseorder.Placed{}},
		{"cancel", placed, func(po *purchaseorder.PurchaseOrder) error { return po.Cancel("ordered twice", now) }, purchaseorder.Cancelled{}},
		{"receive", placed, func(po *purchaseorder.PurchaseOrder) error { return po.ApplyReceipt(full, 0, now) }, purchaseorder.Received{}},
		{"short close", placed, func(po *purchaseorder.PurchaseOrder) error { return po.ShortClose("supplier out of stock", now) }, purchaseorder.ShortClosed{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			po := tc.po(t)
			if tc.name == "edit" || tc.name == "place" {
				po.PullEvents()
			}
			require.NoError(t, tc.step(po))
			evs := po.PullEvents()
			require.Len(t, evs, 1)
			require.IsType(t, tc.want, evs[0])
		})
	}
}

func TestPurchaseOrder_NewRecordsDrafted(t *testing.T) {
	t.Parallel()
	po := draft(t)
	evs := po.PullEvents()
	require.Len(t, evs, 1)
	require.IsType(t, purchaseorder.Drafted{}, evs[0])
}
