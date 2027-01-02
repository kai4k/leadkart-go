package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// shortOrder is a confirmed order of two lines, product a (10 paid + 2 free) and product b (5), where Inventory has
// only haveA units of a and all of b.
func shortOrder(t *testing.T, haveA int64) (o *order.Order, a, b string) {
	t.Helper()
	a, b = ids.NewV7().String(), ids.NewV7().String()
	base := tokenOrderAt(t, order.StateTokenPaid, receiptRef(), "")
	line := base.ConfirmedItems()[0]
	la, lb := line, line
	la.ProductID, la.Quantity, la.FreeQuantity = a, 10, 2
	lb.ProductID, lb.Quantity, lb.FreeQuantity = b, 5, 0
	o, err := order.New(order.NewInput{
		ID: base.ID(), TenantID: base.TenantID(), ApprovedQuotationID: base.ApprovedQuotationID(),
		CustomerLeadID: base.CustomerLeadID(), ConfirmedItems: []quotation.LineItem{la, lb},
		CreatedByMembershipID: base.CreatedByMembershipID(), Now: fixedNow(), NumberSeq: 7,
		TaxBasis: base.TaxBasis(), TaxRule: gsttax.Sales{},
	})
	require.NoError(t, err)
	request := ids.NewV7().String()
	require.NoError(t, o.RecordToken(receiptRef(), memberid.ID(ids.NewV7().String()), fixedNow()))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: memberid.ID(ids.NewV7().String()), Now: fixedNow(), ReservationRequestID: request}))
	require.True(t, o.StockShort(request, []order.Shortfall{{ProductID: a, RequestedQuantity: 12, AvailableQuantity: haveA}}, nil, fixedNow()))
	_ = o.PullEvents()
	return o, a, b
}

func cutInput() order.CutInput {
	return order.CutInput{
		Actor: memberid.ID(ids.NewV7().String()), Now: fixedNow().Add(time.Hour),
		ReservationRequestID: ids.NewV7().String(), TaxRule: gsttax.Sales{},
	}
}

func quantities(o *order.Order) [][3]any {
	var out [][3]any
	for _, it := range o.ConfirmedItems() {
		out = append(out, [3]any{it.ProductID, it.Quantity, it.FreeQuantity})
	}
	return out
}

func TestOrder_ShipAvailableSplitsTheRestIntoABackorder(t *testing.T) {
	t.Parallel()
	o, a, b := shortOrder(t, 5)
	whole := o.SubtotalPaise()
	in := cutInput()

	child, err := o.ShipAvailable(order.ID(ids.NewV7().String()), 8, in)
	require.NoError(t, err)

	// 5 of 12 units: paid = ceil(5*10/12) = 5, no free left for this shipment.
	require.Equal(t, [][3]any{{a, int32(5), int32(0)}, {b, int32(5), int32(0)}}, quantities(o))
	require.Equal(t, [][3]any{{a, int32(5), int32(2)}}, quantities(child))
	require.Equal(t, whole, o.SubtotalPaise()+child.SubtotalPaise())

	require.Equal(t, order.StockAwaiting, o.StockState(), "the order asks again for what it now ships")
	require.Equal(t, in.ReservationRequestID, o.ReservationRequestID())
	require.Equal(t, []order.Event{order.ReservationRetriedEvent{
		OrderID: o.ID(), TenantID: o.TenantID(), ReservationRequestID: in.ReservationRequestID, Items: o.ConfirmedItems(),
		RetriedBy: in.Actor, RetriedAt: in.Now,
	}}, o.PullEvents())

	require.Equal(t, order.StateConfirmed, child.State())
	require.Equal(t, o.ID(), child.BackorderOf())
	require.Equal(t, int64(8), child.NumberSeq())
	require.Equal(t, order.StockShort, child.StockState(), "the backorder waits for goods; Try again asks for them")
	require.Equal(t, []order.Shortfall{{ProductID: a, RequestedQuantity: 7}}, child.StockShortfalls())
	require.Empty(t, child.PullEvents(), "nothing is booked or reserved twice")
}

func TestOrder_ReduceToAvailableCutsTheOrderAndSaysWhy(t *testing.T) {
	t.Parallel()
	o, a, b := shortOrder(t, 5)
	in := cutInput()

	require.Error(t, o.ReduceToAvailable(" ", in), "a reduction needs a reason")
	require.NoError(t, o.ReduceToAvailable("short supply", in))

	require.Equal(t, [][3]any{{a, int32(5), int32(0)}, {b, int32(5), int32(0)}}, quantities(o))
	by, reason, at := o.Reduction()
	require.Equal(t, in.Actor, by)
	require.Equal(t, "short supply", reason)
	require.Equal(t, in.Now, *at)
	require.Equal(t, order.StockAwaiting, o.StockState())
}

func TestOrder_CuttingNeedsAShortConfirmedOrderWithSomethingToShip(t *testing.T) {
	t.Parallel()
	held := confirmedUnder(t, ids.NewV7().String())
	_, err := held.ShipAvailable(order.ID(ids.NewV7().String()), 8, cutInput())
	require.ErrorIs(t, err, order.ErrStockNotShort)

	o := confirmedUnder(t, "r")
	var none []order.Shortfall
	for _, p := range o.ConfirmedPerProduct() {
		none = append(none, order.Shortfall{ProductID: p.ProductID, RequestedQuantity: p.Quantity})
	}
	require.True(t, o.StockShort("r", none, nil, fixedNow()))
	require.ErrorIs(t, o.ReduceToAvailable("short", cutInput()), order.ErrNothingAvailable)
}

func TestOrder_RefuseShortSendsTheOrderBackAndAsksForTheRelease(t *testing.T) {
	t.Parallel()
	o, _, _ := shortOrder(t, 5)
	ref, _ := o.TokenRef()
	release := ids.NewV7().String()

	require.NoError(t, o.RefuseShort(release, memberid.ID(ids.NewV7().String()), fixedNow().Add(time.Hour)))

	require.Equal(t, order.StateTokenPaid, o.State())
	got, _ := o.TokenRef()
	require.Equal(t, ref, got, "the token money is still this order's")
	pending, _ := o.StockReleasePending()
	require.Equal(t, release, pending)
	require.Nil(t, o.ConfirmedAt())
	requireNoStock(t, o)
	events := o.PullEvents()
	require.Len(t, events, 1)
	reopened, ok := events[0].(order.ReopenedEvent)
	require.True(t, ok)
	require.Equal(t, order.ReopenReasonShortStock, reopened.Reason)
	require.NoError(t, o.ResendStockRelease(fixedNow().Add(2*time.Hour)))
	require.Equal(t, order.ReopenReasonShortStock, o.PullEvents()[0].(order.ReopenedEvent).Reason, "a resend says the same")
}
