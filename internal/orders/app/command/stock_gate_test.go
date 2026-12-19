package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

func TestPackOrder_RefusesUntilHeld(t *testing.T) {
	t.Parallel()
	r, requestID := askedOrder(t)
	pack := func(o *order.Order) error { return o.MarkPacked(r.by, now()) }
	move := func() error {
		return r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) { return true, pack(o) })
	}

	require.ErrorIs(t, move(), order.ErrStockNotHeld, "awaiting")
	require.Equal(t, order.StateConfirmed, stored(t, r).State())

	require.True(t, stored(t, r).StockShort(requestID, []order.Shortfall{{ProductID: uuid.NewString(), RequestedQuantity: 1}}, nil, now()))
	require.ErrorIs(t, move(), order.ErrStockNotHeld, "short")

	held, heldRequest := askedOrder(t)
	require.True(t, stored(t, held).StockReserved(heldRequest, now()))
	require.NoError(t, stored(t, held).MarkPacked(held.by, now()))
	require.Equal(t, order.StatePacked, stored(t, held).State())
	require.NoError(t, stored(t, held).MarkPacked(held.by, now()), "a pack again stays a no-op")
}

func TestRetryReservation_AsksAgainUnderANewRequest(t *testing.T) {
	t.Parallel()
	r, requestID := askedOrder(t)
	next := uuid.NewString()
	h := command.NewRetryReservationHandler(r.orders, func() string { return next }, now)
	cmd := command.RetryReservationCommand{TenantID: r.tid, OrderID: r.orderID, By: r.by}

	require.NoError(t, h.Handle(t.Context(), cmd), "awaiting")
	require.Equal(t, requestID, stored(t, r).ReservationRequestID(), "an unanswered request is sent again")
	require.True(t, stored(t, r).StockShort(requestID, []order.Shortfall{{ProductID: uuid.NewString(), RequestedQuantity: 1}}, nil, now()))
	require.NoError(t, h.Handle(t.Context(), cmd))

	o := stored(t, r)
	require.Equal(t, order.StockAwaiting, o.StockState())
	require.Equal(t, next, o.ReservationRequestID())
	require.Empty(t, o.StockShortfalls())
}

// packedUnheld stores a copy of a confirmed order as packed with nothing held, the state no command reaches.
func packedUnheld(t *testing.T) (*ordertest.FakeRepository, tenant.ID, order.ID, membership.ID) {
	t.Helper()
	orders, tid, confirmed, actor := confirmedOrder(t)
	o, err := orders.GetByID(t.Context(), tid, confirmed)
	require.NoError(t, err)
	packed := order.UnmarshalFromDB(order.Snapshot{
		ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: o.ApprovedQuotationID(),
		CustomerLeadID: o.CustomerLeadID(), State: order.StatePacked, ConfirmedItems: o.ConfirmedItems(),
		TaxBasis: o.TaxBasis(), Totals: o.Totals(), CreatedAt: now(), CreatedByMembershipID: actor,
	})
	orders.Store[packed.ID()] = packed
	return orders, tid, packed.ID(), actor
}

func TestInvoiceOrder_StockNotHeldTakesNoNumber(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := packedUnheld(t)
	invoices := invoicetest.NewFakeRepository()
	numbers := invoicenumbertest.NewFakeAllocator()

	_, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, numbers, invoiceDeps(stockFresh()), now, invID).
		Handle(t.Context(), command.InvoiceOrderCommand{
			TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor},
		})

	require.ErrorIs(t, err, order.ErrStockNotHeld)
	require.Empty(t, numbers.Sequences, "a refused invoice takes no number")
}

func TestAutoInvoice_AcksStockNotHeld(t *testing.T) {
	t.Parallel()
	orders, tid, orderID, actor := packedUnheld(t)
	sub := subscribers.NewAutoInvoiceSubscriber(command.NewInvoiceOrderHandler(fakeUoW{}, orders,
		invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh()), now, invID))

	err := sub.Handle(t.Context(), &integrationevents.OrderPackedV1{
		TenantIDClaim: uuid.MustParse(string(tid)), OrderID: string(orderID), PackedByMembershipID: string(actor),
	})

	require.NoError(t, err, "no retry can change what is held")
}
