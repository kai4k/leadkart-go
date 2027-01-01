package purchaseorder_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// One event per fact: each step of a purchase order's life records its own event type.
func TestPurchaseOrder_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	placed := func(t *testing.T) *purchaseorder.PurchaseOrder {
		po := draft(t)
		require.NoError(t, po.Place(company.Parties{}, now))
		po.PullEvents()
		return po
	}
	full := []purchaseorder.LineReceipt{{LineNo: 1, Qty: 100, Free: 10}, {LineNo: 2, Qty: 500}}
	for _, tc := range []struct {
		name string
		po   func(t *testing.T) *purchaseorder.PurchaseOrder
		step func(*purchaseorder.PurchaseOrder) error
		want func(*purchaseorder.PurchaseOrder) purchaseorder.Event
	}{
		{"edit", draft,
			func(po *purchaseorder.PurchaseOrder) error {
				return po.Edit(purchaseorder.Details{SupplierID: po.SupplierID(), Lines: lines()[:1]}, now)
			}, func(po *purchaseorder.PurchaseOrder) purchaseorder.Event {
				return purchaseorder.Edited{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}
			}},
		{"place", draft,
			func(po *purchaseorder.PurchaseOrder) error { return po.Place(company.Parties{}, now) }, func(po *purchaseorder.PurchaseOrder) purchaseorder.Event {
				return purchaseorder.Placed{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}
			}},
		{"cancel", placed, func(po *purchaseorder.PurchaseOrder) error {
			return po.Cancel("ordered twice", company.Parties{}, now)
		}, func(po *purchaseorder.PurchaseOrder) purchaseorder.Event {
			return purchaseorder.Cancelled{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}
		}},
		{"receive", placed, func(po *purchaseorder.PurchaseOrder) error { return po.ApplyReceipt(full, 0, now) }, func(po *purchaseorder.PurchaseOrder) purchaseorder.Event {
			return purchaseorder.Received{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}
		}},
		{"short close", placed, func(po *purchaseorder.PurchaseOrder) error { return po.ShortClose("supplier out of stock", now) }, func(po *purchaseorder.PurchaseOrder) purchaseorder.Event {
			return purchaseorder.ShortClosed{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}
		}},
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
			require.Equal(t, tc.want(po), evs[0])
		})
	}
}

func TestPurchaseOrder_NewRecordsDrafted(t *testing.T) {
	t.Parallel()
	po := draft(t)
	evs := po.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, purchaseorder.Drafted{OrderID: po.ID(), TenantID: po.TenantID(), SupplierID: po.SupplierID(), At: now}, evs[0])
}
