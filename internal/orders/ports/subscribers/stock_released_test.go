package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// reopenPacked sends the fixture's packed order back to quotation (its token is a receipt the person took back) and
// returns the release it waits for.
func (f *fixture) reopenPacked(t *testing.T) string {
	t.Helper()
	token := order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}
	o, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	snap := snapshotOf(o)
	snap.TokenRef = token
	f.orders.Store[f.orderID] = order.UnmarshalFromDB(snap)
	// the order's step of the receipt cancel, as its subscriber runs it (the production path)
	require.NoError(t, command.NewApplyReceiptCancelHandler(fakeUoW{}, f.orders, receipteffecttest.NewFakeRepository(), &fakeMoneyLock{},
		noMoney{orders: f.orders}, now, uuid.NewString).Handle(t.Context(), command.ApplyReceiptCancelCommand{TenantID: f.tenantID, OrderID: f.orderID,
		ReceiptID: receipt.ID(token.ID), Reason: "the cheque came back", By: f.actor, ForOrder: receipt.ForOrder{Choice: receipt.OrderBackToQuotation}}))
	got, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, got.State())
	releaseID, _ := got.StockReleasePending()
	return releaseID
}

// snapshotOf is the order as the adapter would store it (the fields this test file needs).
func snapshotOf(o *order.Order) order.Snapshot {
	return order.Snapshot{
		ID: o.ID(), TenantID: o.TenantID(), ApprovedQuotationID: o.ApprovedQuotationID(), CustomerLeadID: o.CustomerLeadID(), State: o.State(),
		ConfirmedItems: o.ConfirmedItems(), TaxBasis: o.TaxBasis(), Totals: o.Totals(), ConfirmedAt: o.ConfirmedAt(), PackedAt: o.PackedAt(),
		CreatedAt: o.CreatedAt(), CreatedByMembershipID: o.CreatedByMembershipID(), SellerMembershipID: o.SellerMembershipID(),
		NumberSeq: o.NumberSeq(), ReservationRequestID: o.ReservationRequestID(),
	}
}

// Apply credit plan 2 T8: the pack's auto-invoice reaching an order sent back to quotation is acknowledged: the order is
// not packed any more (order.ErrNotPacked), nothing is issued, and a retry could never change that.
func TestAutoInvoice_AcksAnOrderNoLongerPacked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.reopenPacked(t)
	err := f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart", PackedAtUTC: now(), PackedByMembershipID: f.actor.String(),
	})
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, f.orderState(t))
	require.Empty(t, f.invoices.Store, "no invoice is issued")
}

// Inventory's answer ends the order's wait only when it answers the release the order waits for.
func TestStockReleased_EndsTheWaitOfItsRelease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	releaseID := f.reopenPacked(t)
	sub := subscribers.NewStockReleasedSubscriber(command.NewStockReleasedHandler(f.orders))
	answer := func(id string) *inventoryevents.OrderStockReleasedV1 {
		return &inventoryevents.OrderStockReleasedV1{OrderID: uuid.MustParse(f.orderID.String()), ReleaseRequestID: uuid.MustParse(id),
			TenantIDClaim: uuid.MustParse(f.tenantID.String()), OccurredAtUTC: now()}
	}
	pending := func() string {
		o, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
		require.NoError(t, err)
		id, _ := o.StockReleasePending()
		return id
	}
	require.NoError(t, sub.Handle(t.Context(), answer(uuid.NewString())), "a stale answer")
	require.Equal(t, releaseID, pending())
	require.NoError(t, sub.Handle(t.Context(), answer(releaseID)))
	require.Empty(t, pending())
	require.NoError(t, sub.Handle(t.Context(), answer(releaseID)), "a redelivery")
}

// Review G2c B1: an event that arrives after a held batch's printed month ended must not
// produce a tax invoice. The refusal is permanent (a retry cannot change it), so it is
// marked non-retryable and goes to the dead letters for a person; the order stays packed.

func TestAutoInvoice_ExpiredHeldStockIsRefusedWithoutRetry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.stock.expired = true

	err := f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()), PackedByMembershipID: f.actor.String(),
	})

	require.ErrorIs(t, err, order.ErrStockExpired)
	require.True(t, messaging.IsNonRetryable(err), "a retry cannot make expired stock fresh")
	require.Equal(t, order.StatePacked, f.orderState(t))
	_, ierr := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.Error(t, ierr, "no invoice may exist")
}

// The consignment events never invoice or dispatch (review G2g), so expired held stock
// cannot slip an invoice or a shipment through them: the created event only links the note,
// and the delivered event of an order that never left is a conflict.
func TestConsignmentSaga_NeverInvoicesOrDispatchesWhateverTheStock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.stock.expired = true

	require.NoError(t, f.created.Handle(t.Context(), f.createdEvent(uuid.New())))
	require.Equal(t, order.StatePacked, f.orderState(t), "no invoice, so no dispatch")
	_, ierr := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.Error(t, ierr)

	err := f.delivered.Handle(t.Context(), f.deliveredEvent(uuid.New()))
	require.Error(t, err)
	require.Equal(t, order.StatePacked, f.orderState(t))
	_, ierr = f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.Error(t, ierr)
}
