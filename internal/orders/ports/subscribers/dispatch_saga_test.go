package subscribers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest/dispatchrequesttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

type sagaEnqueuer struct{ events []integrationevents.Event }

func (e *sagaEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	e.events = append(e.events, evs...)
	return nil
}

func invoicedOrder(t *testing.T, repo *ordertest.FakeRepository, tid tenant.ID, actor membership.ID) *order.Order {
	t.Helper()
	o, err := order.New(order.NewInput{
		NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID:        quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 5, UnitMrpPaise: 10000, UnitSalePaise: 9000, GstRateBps: 500, HSN: "30049099"}},
		CreatedByMembershipID: actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}, actor, now()))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: now(), ReservationRequestID: uuid.NewString()}))
	require.NoError(t, ordertest.Pack(o, actor, now()))
	require.NoError(t, o.AttachInvoice("inv-1", actor, now()))
	o.PullEvents()
	require.NoError(t, repo.Add(t.Context(), o))
	return o
}

// Each event field reaches the command that decides on it: a swapped attempt, order, note, tenant, actor or
// reason would change a ledger row or an answer below.
func TestDispatchSagaSubscriber_MapsEachEventToItsCommand(t *testing.T) {
	t.Parallel()
	tid, actor := uuid.New(), uuid.New()
	orders, ledger, enq := ordertest.NewFakeRepository(), dispatchrequesttest.NewFakeRepository(), &sagaEnqueuer{}
	o1 := invoicedOrder(t, orders, tenant.ID(tid.String()), membership.ID(actor.String()))
	o2 := invoicedOrder(t, orders, tenant.ID(tid.String()), membership.ID(actor.String()))
	sub := subscribers.NewDispatchSagaSubscriber(
		command.NewStartDispatchHandler(fakeUoW{}, orders, ledger, &fakeMoneyLock{}, noGate{}, enq, now),
		command.NewConfirmDispatchHandler(fakeUoW{}, orders, ledger, enq, now),
		command.NewReverseDispatchHandler(fakeUoW{}, orders, ledger, enq, now))

	attempt1, note1, attempt2, note2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, e := range []struct {
		attempt, note uuid.UUID
		o             *order.Order
	}{{attempt1, note1, o1}, {attempt2, note2, o2}} {
		require.NoError(t, sub.HandleRequested(t.Context(), &dispatchevents.ConsignmentDispatchRequestedV1{
			ConsignmentNoteID: e.note, OrderID: uuid.MustParse(e.o.ID().String()), AttemptID: e.attempt, DocketNumber: "D1",
			RequestedByMembership: actor, TenantIDClaim: tid,
		}))
	}
	tenantID := tenant.ID(tid.String())
	for _, e := range []struct {
		attempt, note uuid.UUID
		o             *order.Order
	}{{attempt1, note1, o1}, {attempt2, note2, o2}} {
		row, err := ledger.GetByID(t.Context(), tenantID, dispatchrequest.ID(e.attempt.String()))
		require.NoError(t, err)
		require.Equal(t, e.o.ID(), row.OrderID())
		require.Equal(t, e.note.String(), row.ConsignmentNoteID())
		require.Equal(t, membership.ID(actor.String()), row.RequestedBy())
		require.Equal(t, dispatchrequest.StatusStarted, row.Status())
	}

	// shipped settles attempt 1 only
	require.NoError(t, sub.HandleShipped(t.Context(), &inventoryevents.OrderStockShippedV1{
		OrderID: uuid.MustParse(o1.ID().String()), AttemptID: attempt1, TenantIDClaim: tid,
	}))
	got1, _ := orders.GetByID(t.Context(), tenantID, o1.ID())
	got2, _ := orders.GetByID(t.Context(), tenantID, o2.ID())
	require.Equal(t, order.StateDispatched, got1.State())
	require.Equal(t, note1.String(), got1.ConsignmentNoteID())
	require.Equal(t, order.StateDispatching, got2.State())

	// refused settles attempt 2 only, with Inventory's reason
	require.NoError(t, sub.HandleShipRefused(t.Context(), &inventoryevents.OrderStockShipRefusedV1{
		OrderID: uuid.MustParse(o2.ID().String()), AttemptID: attempt2, Reason: "order_stock_not_held", TenantIDClaim: tid,
	}))
	got2, _ = orders.GetByID(t.Context(), tenantID, o2.ID())
	require.Equal(t, order.StateInvoiced, got2.State())
	row2, _ := ledger.GetByID(t.Context(), tenantID, dispatchrequest.ID(attempt2.String()))
	require.Equal(t, dispatchrequest.ReasonOrderStockNotHeld, row2.Reason())
	last, ok := enq.events[len(enq.events)-1].(integrationevents.OrderDispatchRefusedV1)
	require.True(t, ok)
	require.Equal(t, attempt2, last.AttemptID)
	require.Equal(t, note2, last.ConsignmentNoteID)
	require.Equal(t, "order_stock_not_held", last.Reason)

	// a code outside the closed list is an error (dead letter), never an answer
	err := sub.HandleShipRefused(t.Context(), &inventoryevents.OrderStockShipRefusedV1{
		OrderID: uuid.MustParse(o1.ID().String()), AttemptID: attempt1, Reason: "made_up", TenantIDClaim: tid,
	})
	require.ErrorIs(t, err, dispatchrequest.ErrInvalid)
	require.True(t, messaging.IsNonRetryable(err), "retrying cannot make the code known: straight to the dead letter")
}

// noGate is a company whose dispatch rule holds no goods.
type noGate struct{}

func (noGate) DispatchMet(context.Context, tenant.ID, *order.Order) (bool, error) {
	return true, nil
}
