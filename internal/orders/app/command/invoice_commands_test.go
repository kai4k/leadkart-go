package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
func packedUnheld(t *testing.T) (*ordertest.FakeRepository, tenancy.ID, order.ID, memberid.ID) {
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

	_, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, numbers, invoiceDeps(stockFresh(), orders), now, invID).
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
		invoicetest.NewFakeRepository(), invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh(), orders), now, invID))

	err := sub.Handle(t.Context(), &integrationevents.OrderPackedV1{
		TenantIDClaim: uuid.MustParse(string(tid)), OrderID: string(orderID), PackedByMembershipID: string(actor),
	})

	require.NoError(t, err, "no retry can change what is held")
}

// packedHeld is a packed order whose stock is held, ready to invoice.
func packedHeld(t *testing.T) (*reopenRig, command.InvoiceOrderCommand) {
	t.Helper()
	r, requestID := askedOrder(t)
	require.True(t, stored(t, r).StockReserved(requestID, now()))
	require.NoError(t, stored(t, r).MarkPacked(r.by, now()))
	return r, command.InvoiceOrderCommand{TenantID: r.tid, OrderID: r.orderID, IssuedByMembership: r.by, Author: invoice.Issuer{MembershipID: r.by}}
}

func TestInvoiceOrder_LinesCarryTheirBatches(t *testing.T) {
	t.Parallel()
	r, cmd := packedHeld(t)
	invoices := invoicetest.NewFakeRepository()
	h := command.NewInvoiceOrderHandler(fakeUoW{}, r.orders, invoices, invoicenumbertest.NewFakeAllocator(), invoiceDeps(stockFresh(), r.orders), now, invID)

	_, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)

	inv, err := invoices.GetByOrderID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	require.Equal(t, "29ABCDE1234F1Z5", inv.Seller().GSTIN)
	for _, li := range inv.LineItems() {
		require.NotEmpty(t, li.Batches, li.SKU)
	}
}

func TestInvoiceOrder_RefusalsTakeNoNumber(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mod  func(*command.InvoiceOrderDeps, *reopenRig)
		want string
	}{
		"no licence valid that day": {func(d *command.InvoiceOrderDeps, _ *reopenRig) { d.Blocks = invoicetest.Parties{Unlicensed: true} }, "drug_licence"},
		"held without batches": {func(d *command.InvoiceOrderDeps, r *reopenRig) {
			d.Batches = invoicetest.Batches{Orders: r.orders, None: true}
		}, "fewer units allocated"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, cmd := packedHeld(t)
			numbers := invoicenumbertest.NewFakeAllocator()
			deps := invoiceDeps(stockFresh(), r.orders)
			c.mod(&deps, r)

			_, err := command.NewInvoiceOrderHandler(fakeUoW{}, r.orders, invoicetest.NewFakeRepository(), numbers, deps, now, invID).
				Handle(t.Context(), cmd)

			require.ErrorContains(t, err, c.want)
			require.Empty(t, numbers.Sequences, "a refused invoice takes no number")
		})
	}
}
