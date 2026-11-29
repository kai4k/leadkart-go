package integrationevents_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

var at = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func TestFromDomainEvent_NamedEventsGetTheirOwnAlias(t *testing.T) {
	t.Parallel()
	tid, sup := tenant.ID(ids.NewV7().String()), ids.NewV7().String()
	for _, tc := range []struct {
		name  string
		event any
		want  string
	}{
		{"po placed", purchaseorder.ChangedEvent{OrderID: purchaseorder.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Action: purchaseorder.ActionPlaced, At: at}, "purchase.po_placed.v1"},
		{"po cancelled", purchaseorder.ChangedEvent{OrderID: purchaseorder.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Action: purchaseorder.ActionCancelled, At: at}, "purchase.purchase_order_changed.v1"},
		{"goods received", goodsreceipt.ChangedEvent{ReceiptID: goodsreceipt.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Action: goodsreceipt.ActionPosted, At: at}, "purchase.goods_received.v1"},
		{"bill posted", bill.ChangedEvent{BillID: bill.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Action: bill.ActionPosted, At: at}, "purchase.bill_posted.v1"},
		{"bill paid", bill.ChangedEvent{BillID: bill.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, Action: bill.ActionPaid, At: at}, "purchase.bill_changed.v1"},
		{"supplier paid", payment.ChangedEvent{PaymentID: payment.ID(ids.NewV7().String()), TenantID: tid, SupplierID: sup, AmountPaise: 5, Action: payment.ActionRecorded, At: at}, "purchase.supplier_paid.v1"},
	} {
		e, err := integrationevents.FromDomainEvent(tc.event)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, e.Topic(), tc.name)
		require.Equal(t, at, e.OccurredAt(), tc.name)
	}
}

func TestFromDomainEvent_BadIDAndUnknownEvent(t *testing.T) {
	t.Parallel()
	_, err := integrationevents.FromDomainEvent(bill.ChangedEvent{BillID: "nope", TenantID: tenant.ID(ids.NewV7().String()), At: at})
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID)
	require.Panics(t, func() { _, _ = integrationevents.FromDomainEvent(struct{}{}) })
}
