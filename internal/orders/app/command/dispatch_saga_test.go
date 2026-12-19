package command_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest/dispatchrequesttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type sagaWorld struct {
	t        *testing.T
	tid      tenant.ID
	actor    membership.ID
	orders   *ordertest.FakeRepository
	requests *dispatchrequesttest.FakeRepository
	enq      *fakeEnqueuer
	gate     *fakeGateFacts
}

func newSagaWorld(t *testing.T) *sagaWorld {
	t.Helper()
	return &sagaWorld{t: t, tid: tenant.ID(uuid.NewString()), actor: membership.ID(uuid.NewString()),
		orders: ordertest.NewFakeRepository(), requests: dispatchrequesttest.NewFakeRepository(), enq: &fakeEnqueuer{}, gate: &fakeGateFacts{}}
}

func (w *sagaWorld) start() command.StartDispatchHandler {
	return command.NewStartDispatchHandler(fakeUoW{}, w.orders, w.requests, &fakeMoneyLock{}, w.gate, w.enq, now)
}
func (w *sagaWorld) confirm() command.ConfirmDispatchHandler {
	return command.NewConfirmDispatchHandler(fakeUoW{}, w.orders, w.requests, w.enq, now)
}
func (w *sagaWorld) reverse() command.ReverseDispatchHandler {
	return command.NewReverseDispatchHandler(fakeUoW{}, w.orders, w.requests, w.enq, now)
}

// order seeds an order in state st with the given confirmed items (default: one line of 10).
func (w *sagaWorld) order(st order.State, items ...quotation.LineItem) *order.Order {
	w.t.Helper()
	base := seedInvoicedOrder(w.t, w.orders, w.tid, w.actor)
	b, err := w.orders.GetByID(w.t.Context(), w.tid, base)
	require.NoError(w.t, err)
	if items == nil {
		items = b.ConfirmedItems()
	}
	invoiceID := "inv-1"
	if st == order.StatePacked || st == order.StateConfirmed {
		invoiceID = ""
	}
	o := order.UnmarshalFromDB(order.Snapshot{
		ID: order.ID(uuid.NewString()), TenantID: w.tid, ApprovedQuotationID: b.ApprovedQuotationID(),
		CustomerLeadID: b.CustomerLeadID(), State: st, ConfirmedItems: items, TaxBasis: b.TaxBasis(), Totals: b.Totals(),
		InvoiceID: invoiceID, CreatedAt: now(), CreatedByMembershipID: w.actor,
	})
	w.orders.Store[o.ID()] = o
	return o
}

func (w *sagaWorld) cmd(orderID order.ID) command.StartDispatchCommand {
	return command.StartDispatchCommand{
		TenantID: w.tid, AttemptID: dispatchrequest.ID(uuid.NewString()), OrderID: orderID,
		ConsignmentNoteID: uuid.NewString(), RequestedBy: w.actor,
	}
}

func (w *sagaWorld) state(id order.ID) order.State {
	w.t.Helper()
	o, err := w.orders.GetByID(w.t.Context(), w.tid, id)
	require.NoError(w.t, err)
	return o.State()
}

func (w *sagaWorld) ledger(id dispatchrequest.ID) *dispatchrequest.Request {
	w.t.Helper()
	r, err := w.requests.GetByID(w.t.Context(), w.tid, id)
	require.NoError(w.t, err)
	return r
}

func line(product string, qty int32) quotation.LineItem {
	return quotation.LineItem{ProductID: product, SKU: "S-" + product[:4], Quantity: qty, UnitMrpPaise: 10000, UnitSalePaise: 9000, GstRateBps: 500, HSN: "30049099"}
}

func TestStartDispatch_InvoicedOrderStartsAndAnswersItems(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	p1, p2 := uuid.NewString(), uuid.NewString()
	o := w.order(order.StateInvoiced, line(p1, 4), line(p2, 7), line(p1, 6))
	cmd := w.cmd(o.ID())

	require.NoError(t, w.start().Handle(t.Context(), cmd))

	require.Equal(t, order.StateDispatching, w.state(o.ID()))
	req := w.ledger(cmd.AttemptID)
	require.Equal(t, dispatchrequest.StatusStarted, req.Status())
	require.Len(t, w.enq.events, 1)
	got, ok := w.enq.events[0].(integrationevents.OrderDispatchStartedV1)
	require.True(t, ok, "got %T", w.enq.events[0])
	require.Equal(t, []integrationevents.DispatchItem{
		{ProductID: uuid.MustParse(p1), Quantity: 10}, {ProductID: uuid.MustParse(p2), Quantity: 7},
	}, got.Items, "summed per product across lines, in first-seen order")
	require.Equal(t, cmd.AttemptID.String(), got.AttemptID.String())
	require.Equal(t, cmd.ConsignmentNoteID, got.ConsignmentNoteID.String())
	require.Equal(t, w.actor.String(), got.RequestedByMembership.String())
	require.Equal(t, w.tid.String(), got.TenantID().String())
}

func TestStartDispatch_RefusalsChangeNoOrder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		seed   func(w *sagaWorld) order.ID
		reason dispatchrequest.Reason
	}{
		{"not found", func(*sagaWorld) order.ID { return order.ID(uuid.NewString()) }, dispatchrequest.ReasonOrderNotInvoiced},
		{"not invoiced yet", func(w *sagaWorld) order.ID { return w.order(order.StateConfirmed).ID() }, dispatchrequest.ReasonOrderNotInvoiced},
		{"packed", func(w *sagaWorld) order.ID { return w.order(order.StatePacked).ID() }, dispatchrequest.ReasonOrderNotInvoiced},
		{"cancelled", func(w *sagaWorld) order.ID { return w.order(order.StateCancelled).ID() }, dispatchrequest.ReasonOrderNotDispatchable},
		{"already dispatching", func(w *sagaWorld) order.ID { return w.order(order.StateDispatching).ID() }, dispatchrequest.ReasonOrderNotDispatchable},
		{"already dispatched", func(w *sagaWorld) order.ID { return w.order(order.StateDispatched).ID() }, dispatchrequest.ReasonOrderNotDispatchable},
		{"no confirmed items", func(w *sagaWorld) order.ID { return w.order(order.StateInvoiced, []quotation.LineItem{}...).ID() }, dispatchrequest.ReasonOrderStockMismatch},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newSagaWorld(t)
			id := c.seed(w)
			var before order.State
			if o, ok := w.orders.Store[id]; ok {
				before = o.State()
			}
			cmd := w.cmd(id)

			require.NoError(t, w.start().Handle(t.Context(), cmd), "a domain refusal is an answer, never an error")

			if before != "" {
				require.Equal(t, before, w.state(id), "the order is untouched")
			}
			req := w.ledger(cmd.AttemptID)
			require.Equal(t, dispatchrequest.StatusRefused, req.Status())
			require.Equal(t, c.reason, req.Reason())
			require.Len(t, w.enq.events, 1)
			got, ok := w.enq.events[0].(integrationevents.OrderDispatchRefusedV1)
			require.True(t, ok, "got %T", w.enq.events[0])
			require.Equal(t, c.reason.String(), got.Reason)
			require.Equal(t, cmd.ConsignmentNoteID, got.ConsignmentNoteID.String())
		})
	}
}

// A stale request is never accepted late: attempt A was refused while the order was not invoiced; the order
// is invoiced since; A delivered again is answered from the ledger.
func TestStartDispatch_AStaleRequestIsAnsweredFromTheLedger(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StatePacked)
	cmd := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), cmd))

	w.orders.Store[o.ID()] = order.UnmarshalFromDB(order.Snapshot{
		ID: o.ID(), TenantID: w.tid, ApprovedQuotationID: o.ApprovedQuotationID(), CustomerLeadID: o.CustomerLeadID(),
		State: order.StateInvoiced, ConfirmedItems: o.ConfirmedItems(), TaxBasis: o.TaxBasis(), Totals: o.Totals(), InvoiceID: "inv-9",
	})
	w.enq.events = nil

	require.NoError(t, w.start().Handle(t.Context(), cmd))

	require.Equal(t, order.StateInvoiced, w.state(o.ID()))
	require.Len(t, w.enq.events, 1)
	got, ok := w.enq.events[0].(integrationevents.OrderDispatchRefusedV1)
	require.True(t, ok, "got %T", w.enq.events[0])
	require.Equal(t, "order_not_invoiced", got.Reason)
}

func TestStartDispatch_ARedeliveryAnswersTheCurrentLedgerState(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StateInvoiced)
	cmd := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), cmd))
	require.NoError(t, w.start().Handle(t.Context(), cmd))
	require.IsType(t, integrationevents.OrderDispatchStartedV1{}, w.enq.events[1], "started answers started again")

	require.NoError(t, w.confirm().Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: cmd.AttemptID}))
	w.enq.events = nil
	require.NoError(t, w.start().Handle(t.Context(), cmd))
	require.Len(t, w.enq.events, 1)
	require.IsType(t, integrationevents.OrderDispatchedV1{}, w.enq.events[0], "dispatched answers dispatched")
	require.Equal(t, order.StateDispatched, w.state(o.ID()))
}

func TestConfirmDispatch_DispatchesOnce(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StateInvoiced)
	start := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), start))
	w.enq.events = nil
	confirm := command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID}

	require.NoError(t, w.confirm().Handle(t.Context(), confirm))

	got, err := w.orders.GetByID(t.Context(), w.tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateDispatched, got.State())
	require.NotNil(t, got.DispatchedAt())
	require.Equal(t, start.ConsignmentNoteID, got.ConsignmentNoteID())
	require.Equal(t, dispatchrequest.StatusDispatched, w.ledger(start.AttemptID).Status())
	require.Len(t, w.enq.events, 1)
	ev, ok := w.enq.events[0].(integrationevents.OrderDispatchedV1)
	require.True(t, ok)
	require.Equal(t, start.AttemptID.String(), ev.AttemptID.String())
	require.Equal(t, w.actor.String(), ev.DispatchedByMembership.String())

	at := *got.DispatchedAt()
	require.NoError(t, w.confirm().Handle(t.Context(), confirm), "a second delivery")
	again, _ := w.orders.GetByID(t.Context(), w.tid, o.ID())
	require.True(t, at.Equal(*again.DispatchedAt()), "the order is unchanged")
	require.Len(t, w.enq.events, 2, "the answer is enqueued again")
	require.IsType(t, integrationevents.OrderDispatchedV1{}, w.enq.events[1])
}

func TestConfirmDispatch_AnUnknownAttemptIsAnError(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	err := w.confirm().Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: dispatchrequest.ID(uuid.NewString())})
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound)
	err = w.reverse().Handle(t.Context(), command.ReverseDispatchCommand{TenantID: w.tid, AttemptID: dispatchrequest.ID(uuid.NewString()), Reason: dispatchrequest.ReasonOrderStockExpired})
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound)
	require.Empty(t, w.enq.events)
}

func TestReverseDispatch_PutsTheOrderBackToInvoiced(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StateInvoiced)
	start := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), start))
	w.enq.events = nil
	rev := command.ReverseDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID, Reason: dispatchrequest.ReasonOrderStockExpired}

	require.NoError(t, w.reverse().Handle(t.Context(), rev))

	require.Equal(t, order.StateInvoiced, w.state(o.ID()))
	req := w.ledger(start.AttemptID)
	require.Equal(t, dispatchrequest.StatusRefused, req.Status())
	require.Equal(t, dispatchrequest.ReasonOrderStockExpired, req.Reason())
	require.Len(t, w.enq.events, 1)
	ev, ok := w.enq.events[0].(integrationevents.OrderDispatchRefusedV1)
	require.True(t, ok)
	require.Equal(t, "order_stock_expired", ev.Reason, "Inventory's reason is passed through")

	require.NoError(t, w.reverse().Handle(t.Context(), rev), "a second delivery answers again")
	require.Equal(t, order.StateInvoiced, w.state(o.ID()))
	require.Len(t, w.enq.events, 2)

	// and the order can be dispatched again by a new attempt
	require.NoError(t, w.start().Handle(t.Context(), w.cmd(o.ID())))
	require.Equal(t, order.StateDispatching, w.state(o.ID()))
}

func TestConfirmAfterReverse_AnswersTheLedgerAndChangesNothing(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StateInvoiced)
	start := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), start))
	require.NoError(t, w.reverse().Handle(t.Context(), command.ReverseDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID, Reason: dispatchrequest.ReasonOrderStockMismatch}))
	w.enq.events = nil

	require.NoError(t, w.confirm().Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID}))

	require.Equal(t, order.StateInvoiced, w.state(o.ID()))
	require.IsType(t, integrationevents.OrderDispatchRefusedV1{}, w.enq.events[0])
}

// countingLedger counts the reads and the row locks of the ledger.
type countingLedger struct {
	dispatchrequest.Repository
	gets, updates int
}

func (c *countingLedger) GetByID(ctx context.Context, tid tenant.ID, id dispatchrequest.ID) (*dispatchrequest.Request, error) {
	c.gets++
	return c.Repository.GetByID(ctx, tid, id)
}

func (c *countingLedger) UpdateByID(ctx context.Context, tid tenant.ID, id dispatchrequest.ID, m func(*dispatchrequest.Request) (bool, error)) error {
	c.updates++
	return c.Repository.UpdateByID(ctx, tid, id, m)
}

// A step takes the ledger row lock once and does not read the row again.
func TestSettle_TakesTheLedgerLockOnceAndDoesNotReRead(t *testing.T) {
	t.Parallel()
	w := newSagaWorld(t)
	o := w.order(order.StateInvoiced)
	start := w.cmd(o.ID())
	require.NoError(t, w.start().Handle(t.Context(), start))
	ledger := &countingLedger{Repository: w.requests}
	confirm := command.NewConfirmDispatchHandler(fakeUoW{}, w.orders, ledger, w.enq, now)

	require.NoError(t, confirm.Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID}))
	require.Equal(t, 1, ledger.updates)
	require.Zero(t, ledger.gets)

	require.NoError(t, confirm.Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: w.tid, AttemptID: start.AttemptID}))
	require.Equal(t, 2, ledger.updates, "a settled request is answered from the same locked read")
	require.Zero(t, ledger.gets)
}
