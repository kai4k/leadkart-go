package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// reopenRig is one order whose token is a receipt, and the confirm.
type reopenRig struct {
	orders  *ordertest.FakeRepository
	events  *fakeEnqueuer
	tid     tenancy.ID
	orderID order.ID
	by      memberid.ID
	token   order.TokenRef
}

func newReopenRig(t *testing.T) *reopenRig {
	t.Helper()
	r := &reopenRig{orders: ordertest.NewFakeRepository(), events: &fakeEnqueuer{}, tid: tenancy.ID(uuid.NewString()), by: memberid.ID(uuid.NewString())}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: oID(), TenantID: r.tid, ApprovedQuotationID: qID(),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, ListRatePaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: r.by, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, r.orders.Add(t.Context(), o))
	r.orderID = o.ID()
	r.token = r.takeToken(t)
	return r
}

// takeToken gives the waiting order a fresh receipt token.
func (r *reopenRig) takeToken(t *testing.T) order.TokenRef {
	t.Helper()
	ref := order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.RecordToken(ref, r.by, now())
	}))
	return ref
}

func (r *reopenRig) confirm(t *testing.T) error {
	t.Helper()
	_, err := confirmWithoutCredit(fakeUoW{}, r.orders, r.events).Handle(t.Context(), command.ConfirmOrderCommand{
		TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
	return err
}

func (r *reopenRig) order(t *testing.T) *order.Order {
	t.Helper()
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return o
}

// confirmedEvents is every orders.order_confirmed.v1 the confirms enqueued.
func (r *reopenRig) confirmedEvents() []integrationevents.OrderConfirmedV1 {
	var out []integrationevents.OrderConfirmedV1
	for _, e := range r.events.events {
		if c, ok := e.(integrationevents.OrderConfirmedV1); ok {
			out = append(out, c)
		}
	}
	return out
}

// A confirm sends the request id the order waits on, and a confirm again asks the same reservation.
func TestConfirm_SendsTheOrdersReservationRequest(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	require.NoError(t, r.confirm(t))
	require.NoError(t, r.confirm(t), "a confirm again is idempotent")
	sent := r.confirmedEvents()
	require.Len(t, sent, 2)
	require.NotEmpty(t, sent[0].ReservationRequestID)
	require.Equal(t, sent[0].ReservationRequestID, sent[1].ReservationRequestID)
	require.Equal(t, sent[0].ReservationRequestID, r.order(t).ReservationRequestID())
}

func TestResendStockRelease_NoReleaseWaitingIsNothingPending(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	err := command.NewResendStockReleaseHandler(r.orders, now).Handle(t.Context(),
		command.ResendStockReleaseCommand{TenantID: r.tid, OrderID: r.orderID})
	require.ErrorIs(t, err, command.ErrNothingPending)
}
