package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement/cancelsettlementtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest/dispatchrequesttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// fakeStock answers the Inventory expiry and MRP questions with switchable answers.
type fakeStock struct {
	expired bool
	noMRP   *command.HeldBatch
}

// fakeTerms: 30 days on a UTC business day.
type fakeTerms struct{}

func (fakeTerms) InvoiceTerms(context.Context, tenancy.ID) (int, int, error) { return 30, 0, nil }

func (g *fakeStock) HoldsExpiredStock(context.Context, tenancy.ID, order.ID) (bool, error) {
	return g.expired, nil
}

// HeldBatchMissingForInvoice: noMRP, else every held batch has its MRP.
func (g *fakeStock) HeldBatchMissingForInvoice(context.Context, tenancy.ID, order.ID) (command.HeldBatch, bool, error) {
	if g.noMRP != nil {
		return *g.noMRP, true, nil
	}
	return command.HeldBatch{}, false, nil
}

// fakeMoneyLock takes no lock: the fake repositories need none.
type fakeMoneyLock struct{}

func (*fakeMoneyLock) LockMoney(context.Context, tenancy.ID, string) error { return nil }

func (*fakeMoneyLock) LockMoneyOfMany(context.Context, tenancy.ID, []string) error { return nil }

// recordingEnqueuer keeps the events a command records.
type recordingEnqueuer struct{ events []integrationevents.Event }

func (r *recordingEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	r.events = append(r.events, evs...)
	return nil
}

// nopEnqueuer drops the events a command records.
type nopEnqueuer struct{}

func (nopEnqueuer) EnqueueInTx(context.Context, ...integrationevents.Event) error { return nil }

type fakeUoW struct{}

func (fakeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

func now() time.Time { return time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC) }

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fixture is the full saga harness: fakes + every command handler + the four
// subscribers, plus one order seeded to `packed`.
type fixture struct {
	tenantID tenancy.ID
	actor    memberid.ID
	orderID  order.ID
	orders   *ordertest.FakeRepository
	invoices *invoicetest.FakeRepository
	notes    *creditnotetest.FakeRepository
	stock    *fakeStock

	autoInvoice *subscribers.AutoInvoiceSubscriber
	created     *subscribers.ConsignmentCreatedSubscriber
	delivered   *subscribers.ConsignmentDeliveredSubscriber
	cancelComp  *subscribers.CancelCompensationSubscriber

	settlements *cancelsettlementtest.FakeRepository
	noteEvents  recordingEnqueuer
}

// invoicedOpen is the order money of the fixture's books: an order with an invoice has its receivable open; nothing is
// paid or earmarked (the settlement here issues the cancellation note only).
type invoicedOpen struct{ orders *ordertest.FakeRepository }

func (m invoicedOpen) GetOrderMoneyFacts(ctx context.Context, tid tenancy.ID, orderID, _ string) (order.MoneyFacts, error) {
	o, err := m.orders.GetByID(ctx, tid, order.ID(orderID))
	if err != nil {
		return order.MoneyFacts{}, err
	}
	return order.MoneyFacts{State: o.State(), Invoiced: o.InvoiceID() != "", ReceivableOpen: true}, nil
}

func (invoicedOpen) ListChequesInHandForOrder(context.Context, tenancy.ID, string) ([]order.ChequeRef, error) {
	return nil, nil
}

func (invoicedOpen) PaymentReferenceTaken(context.Context, tenancy.ID, string) (bool, error) {
	return false, nil
}

func (invoicedOpen) ChequeReturnedSincePaise(context.Context, tenancy.ID, string, time.Time) (int64, error) {
	return 0, nil
}

func (invoicedOpen) RefreshReceivable(context.Context, tenancy.ID, order.ID) error { return nil }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		tenantID: tenancy.ID(uuid.NewString()),
		actor:    memberid.ID(uuid.NewString()),
		orders:   ordertest.NewFakeRepository(),
		invoices: invoicetest.NewFakeRepository(),
		notes:    creditnotetest.NewFakeRepository(),
		stock:    &fakeStock{},
	}
	alloc := invoicenumbertest.NewFakeAllocator()
	uow := fakeUoW{}
	newInvoiceID := func() invoice.ID { return invoice.ID(uuid.NewString()) }
	newNoteID := func() creditnote.ID { return creditnote.ID(uuid.NewString()) }

	invoiceOrder := command.NewInvoiceOrderHandler(uow, f.orders, f.invoices, alloc, command.InvoiceOrderDeps{Stock: f.stock, HeldGaps: f.stock, Parties: quotationtest.SupplyStates{}, Terms: fakeTerms{}, Events: nopEnqueuer{},
		Blocks: invoicetest.Parties{}, Batches: invoicetest.Batches{Orders: f.orders}}, now, newInvoiceID)
	attach := command.NewAttachConsignmentHandler(f.orders)
	deliver := command.NewMarkOrderDeliveredHandler(f.orders, now)
	f.settlements = cancelsettlementtest.NewFakeRepository()
	settle := command.NewSettleOrderCancellationHandler(uow, &fakeMoneyLock{}, command.SettleOrderCancellationDeps{
		Orders: f.orders, Settlements: f.settlements, Receipts: receipttest.NewFakeRepository(), Payments: paymenttest.NewFakeRepository(),
		Refunds: advancerefundtest.NewFakeRepository(), Numbers: documentnumbertest.NewFakeAllocator(), OnOrder: invoicedOpen{f.orders},
		Receivables: invoicedOpen{f.orders}, Terms: fakeTerms{},
		Notes:        command.MintCreditNoteDeps{Events: &f.noteEvents, CreditNotes: f.notes, Invoices: f.invoices, Allocator: alloc, Now: now, NewCreditNoteID: newNoteID},
		NewPaymentID: func() payment.ID { return payment.ID(uuid.NewString()) }, NewReceiptID: func() receipt.ID { return receipt.ID(uuid.NewString()) },
		NewRefundID: func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) },
	}, now)

	f.autoInvoice = subscribers.NewAutoInvoiceSubscriber(invoiceOrder)
	f.created = subscribers.NewConsignmentCreatedSubscriber(attach, silentLog())
	f.delivered = subscribers.NewConsignmentDeliveredSubscriber(attach, deliver, silentLog())
	f.cancelComp = subscribers.NewCancelCompensationSubscriber(settle)

	// Seed an order at `packed` — the state at which the saga races begin.
	o, err := order.New(order.NewInput{NumberSeq: 1,
		ID:                  order.ID(uuid.NewString()),
		TenantID:            f.tenantID,
		ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID:      quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems: []quotation.LineItem{{
			ProductID: uuid.NewString(), SKU: "SKU-1", Quantity: 10,
			UnitMrpPaise: 10000, UnitSalePaise: 9000, GstRateBps: 500, HSN: "30049099",
		}},
		CreatedByMembershipID: f.actor,
		Now:                   now(),
		TaxRule:               gsttax.Sales{},
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}, f.actor, now()))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: f.actor, Now: now(), ReservationRequestID: uuid.NewString()}))
	require.NoError(t, ordertest.Pack(o, f.actor, now()))
	o.PullEvents()
	require.NoError(t, f.orders.Add(t.Context(), o))
	f.orderID = o.ID()
	return f
}

func (f *fixture) orderState(t *testing.T) order.State {
	t.Helper()
	o, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	return o.State()
}

func (f *fixture) createdEvent(cnID uuid.UUID) *dispatchevents.ConsignmentNoteCreatedV1 {
	return &dispatchevents.ConsignmentNoteCreatedV1{
		ConsignmentNoteID:     cnID,
		TenantIDClaim:         uuid.MustParse(f.tenantID.String()),
		OrderID:               uuid.MustParse(f.orderID.String()),
		CarrierName:           "BlueDart",
		BoxCount:              2,
		WeightGrams:           1500,
		CreatedByMembershipID: uuid.MustParse(f.actor.String()),
		OccurredAtUTC:         now(),
	}
}

func (f *fixture) deliveredEvent(cnID uuid.UUID) *dispatchevents.ConsignmentDeliveredV1 {
	return &dispatchevents.ConsignmentDeliveredV1{
		ConsignmentNoteID:        cnID,
		TenantIDClaim:            uuid.MustParse(f.tenantID.String()),
		OrderID:                  uuid.MustParse(f.orderID.String()),
		DeliveredAtUTC:           now(),
		TransitionedByMembership: uuid.MustParse(f.actor.String()),
		OccurredAtUTC:            now(),
	}
}

// invoiceAndDispatch takes the seeded order through the auto-invoice and the goods leaving.
func (f *fixture) invoiceAndDispatch(t *testing.T) {
	t.Helper()
	f.invoiceAndDispatchNote(t, uuid.NewString())
}

// invoiceAndDispatchNote is invoiceAndDispatch for the note the order is linked to.
func (f *fixture) invoiceAndDispatchNote(t *testing.T, noteID string) {
	t.Helper()
	require.NoError(t, f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(),
	}))
	ledger, enq, attempt := dispatchrequesttest.NewFakeRepository(), &sagaEnqueuer{}, dispatchrequest.ID(uuid.NewString())
	require.NoError(t, command.NewStartDispatchHandler(fakeUoW{}, f.orders, ledger, &fakeMoneyLock{}, noGate{}, enq, now).Handle(t.Context(), command.StartDispatchCommand{
		TenantID: f.tenantID, AttemptID: attempt, OrderID: f.orderID, ConsignmentNoteID: noteID, RequestedBy: f.actor,
	}))
	require.NoError(t, command.NewConfirmDispatchHandler(fakeUoW{}, f.orders, ledger, enq, now).Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: f.tenantID, AttemptID: attempt}))
}

// TestConsignmentCreated_OnlyLinksTheNote pins review G2g: the consignment-created event
// links the note and nothing else. The order is not invoiced by it (that is the
// auto-invoice's job) and is not dispatched by it (the goods have not left).
func TestConsignmentCreated_OnlyLinksTheNote(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cn := uuid.New()

	require.NoError(t, f.created.Handle(t.Context(), f.createdEvent(cn)))

	require.Equal(t, order.StatePacked, f.orderState(t))
	o, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	require.Equal(t, cn.String(), o.ConsignmentNoteID())
	require.Nil(t, o.DispatchedAt())
	_, err = f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.Error(t, err, "the created event must not mint the invoice")
}

// TestConsignmentCreated_AfterAutoInvoiceKeepsTheOrderInvoiced: normal path, the order is
// invoiced and stays invoiced with the note linked.
func TestConsignmentCreated_AfterAutoInvoiceKeepsTheOrderInvoiced(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	require.NoError(t, f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(),
	}))
	require.Equal(t, order.StateInvoiced, f.orderState(t))

	require.NoError(t, f.created.Handle(t.Context(), f.createdEvent(uuid.New())))
	require.Equal(t, order.StateInvoiced, f.orderState(t))
}

// TestConsignmentCreated_ReplayAcks: redelivery of the same event after the
// order has moved on must ack (same consignment ⇒ domain no-op).
func TestConsignmentCreated_ReplayAcks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cn := uuid.New()
	require.NoError(t, f.created.Handle(t.Context(), f.createdEvent(cn)))
	f.invoiceAndDispatchNote(t, cn.String())
	require.NoError(t, f.created.Handle(t.Context(), f.createdEvent(cn)), "replay must ack")
	require.Equal(t, order.StateDispatched, f.orderState(t))
}

// TestConsignmentDelivered_LinksAndDeliversADispatchedOrder: the delivered event of a note
// whose created event was lost still delivers the dispatched order.
func TestConsignmentDelivered_LinksAndDeliversADispatchedOrder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cn := uuid.New()
	f.invoiceAndDispatchNote(t, cn.String())

	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)))

	require.Equal(t, order.StateDelivered, f.orderState(t))
}

// TestConsignmentDelivered_ForAnOrderThatNeverLeftIsAConflict: a delivered note can exist only
// for an order the dispatch saga moved to dispatched. An order that is not dispatched
// is a genuine conflict (retry, then the dead letter for a person), and nothing is repaired
// from here: no invoice is minted, the order does not move.
func TestConsignmentDelivered_ForAnOrderThatNeverLeftIsAConflict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	err := f.delivered.Handle(t.Context(), f.deliveredEvent(uuid.New()))

	require.Error(t, err)
	require.Equal(t, order.StatePacked, f.orderState(t))
	_, ierr := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.Error(t, ierr, "the delivered event must not mint the invoice")
}

// TestConsignmentDelivered_ReplayAcks: redelivery after delivery (and even
// after manual completion) must ack.
func TestConsignmentDelivered_ReplayAcks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cn := uuid.New()
	f.invoiceAndDispatchNote(t, cn.String())
	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)))
	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)), "replay must ack")
	require.Equal(t, order.StateDelivered, f.orderState(t))
}

// cancelOrder cancels the order as it stands (the settlement reads the cancel's request from the order, never from the event) and
// returns the event of that cancel.
func (f *fixture) cancelOrder(t *testing.T, reason string) *integrationevents.OrderCancelledV1 {
	t.Helper()
	o, err := f.orders.GetByID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	prior := o.State()
	require.NoError(t, f.orders.UpdateByID(t.Context(), f.tenantID, f.orderID, func(o *order.Order) (bool, error) {
		return true, o.Cancel(reason, "", nil, f.actor, "", now())
	}))
	return f.cancelledEvent(prior, reason)
}

// TestConsignmentDelivered_RedeliveryIsANoOp (round 2, item 1): the handler is replay-safe because
// a redelivery to an order already delivered, or later (complete), changes nothing and writes
// nothing: one delivered transition (one outbox event, so one audit row) however often the event
// arrives.
func TestConsignmentDelivered_RedeliveryIsANoOp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cn := uuid.New()
	f.invoiceAndDispatchNote(t, cn.String())
	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)))
	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)), "a redelivery to a delivered order")
	require.NoError(t, command.NewCompleteOrderHandler(f.orders, now).Handle(t.Context(), command.CompleteOrderCommand{
		TenantID: f.tenantID, OrderID: f.orderID, TransitionedByMembership: f.actor,
	}))
	written := len(f.orders.DrainedEvents)

	require.NoError(t, f.delivered.Handle(t.Context(), f.deliveredEvent(cn)), "a redelivery to a completed order")

	require.Equal(t, order.StateComplete, f.orderState(t), "a redelivery never steps the order back")
	require.Len(t, f.orders.DrainedEvents, written, "a redelivery writes nothing")
	delivered := 0
	for _, e := range f.orders.DrainedEvents {
		if a, ok := e.(order.AdvancedEvent); ok && a.NewState == order.StateDelivered {
			delivered++
		}
	}
	require.Equal(t, 1, delivered, "one delivered transition, audited once")
}

func (f *fixture) cancelledEvent(priorState order.State, reason string) *integrationevents.OrderCancelledV1 {
	return &integrationevents.OrderCancelledV1{
		OrderID:               f.orderID.String(),
		TenantIDClaim:         uuid.MustParse(f.tenantID.String()),
		PriorState:            priorState.String(),
		Reason:                reason,
		CancelledAtUTC:        now(),
		CancelledByMembership: f.actor.String(),
	}
}

// TestCancelCompensation_MintsCancellationNote: an order cancelled at
// `invoiced` mints exactly one cancellation note for the invoice grand total;
// replays mint nothing further (one-per-invoice natural key).
func TestCancelCompensation_MintsCancellationNote(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// Invoice the order so there is something to reverse.
	f.invoiceAndDispatch(t)
	inv, err := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)

	evt := f.cancelOrder(t, "customer withdrew")
	require.NoError(t, f.cancelComp.Handle(t.Context(), evt))

	notes, err := f.notes.ListByInvoice(t.Context(), f.tenantID, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, inv.GrandTotalPaise(), notes[0].AmountPaise())
	require.Equal(t, "CN/26-27/00001", notes[0].Number().String())

	require.Equal(t, 1, f.settlements.Len(), "the settlement is recorded")

	// Replay: acks, no second note, one settlement.
	require.NoError(t, f.cancelComp.Handle(t.Context(), evt))
	notes, err = f.notes.ListByInvoice(t.Context(), f.tenantID, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, 1, f.settlements.Len())
	require.Len(t, f.noteEvents.events, 1, "the cancellation note is published once, redelivery adds none")
	ev, ok := f.noteEvents.events[0].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, "cancellation_note", ev.Kind)

	// The settlement is judged on the order's stored request (review m1), so an event that lost its member is no malformed one: it acks
	// and settles nothing twice. An order that is not there is never retried.
	bad := f.cancelledEvent(order.StateInvoiced, "x")
	bad.CancelledByMembership = ""
	require.NoError(t, f.cancelComp.Handle(t.Context(), bad))
	require.Equal(t, 1, f.settlements.Len())
	gone := f.cancelledEvent(order.StateInvoiced, "x")
	gone.OrderID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(f.cancelComp.Handle(t.Context(), gone)))
}

// TestCancelCompensation_NoReversalOutsideInvoicedWindow: pre-invoice cancels
// have nothing to reverse; post-delivery cancels are operator-driven returns.
// Both ack without minting, and record the (empty) settlement.
func TestCancelCompensation_NoReversalOutsideInvoicedWindow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	evt := f.cancelOrder(t, "changed mind")
	require.NoError(t, f.cancelComp.Handle(t.Context(), evt))
	require.Empty(t, f.notes.Store, "prior=%s must not mint", evt.PriorState)
	require.Equal(t, 1, f.settlements.Len(), "prior=%s is settled", evt.PriorState)
}

// TestAutoInvoice_ReplayAcks: a second order_packed delivery hits the
// one-invoice-per-order natural key and acks.
func TestAutoInvoice_ReplayAcks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	evt := &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(),
	}
	require.NoError(t, f.autoInvoice.Handle(t.Context(), evt))
	require.NoError(t, f.autoInvoice.Handle(t.Context(), evt), "replay must ack")
	require.Equal(t, order.StateInvoiced, f.orderState(t))
}

// Review t4 m7: an auto-invoice stopped by a missing field is not retried (a retry cannot fill the
// record): the handler answers a NonRetryable missing_field, the order stays packed and no invoice
// is issued. It is issued by hand once the batch has its MRP.
func TestAutoInvoice_MissingFieldIsNonRetryable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.stock.noMRP = &command.HeldBatch{ID: uuid.NewString(), Number: "NB24", Field: "mrp"}
	err := f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(),
	})
	require.ErrorIs(t, err, completeness.ErrMissingField)
	require.True(t, messaging.IsNonRetryable(err), "a retry cannot fill the record: %v", err)
	require.Equal(t, order.StatePacked, f.orderState(t))
	require.Empty(t, f.invoices.Store, "no invoice is issued")
}

// WithinTenantTx runs the closure directly: the fake repositories need no real tx.
func (fakeUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}
