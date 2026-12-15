package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest/dispatchrequesttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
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
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeUoW runs the closure directly — the fake repos need no real tx.
type fakeUoW struct{}

func (fakeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

// fakeEnqueuer records enqueued integration events.
type fakeEnqueuer struct{ events []integrationevents.Event }

func (f *fakeEnqueuer) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	f.events = append(f.events, evs...)
	return nil
}

func now() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

func qID() quotation.ID   { return quotation.ID(uuid.NewString()) }
func oID() order.ID       { return order.ID(uuid.NewString()) }
func invID() invoice.ID   { return invoice.ID(uuid.NewString()) }
func cnID() creditnote.ID { return creditnote.ID(uuid.NewString()) }
func payID() payment.ID   { return payment.ID(uuid.NewString()) }

// sampleItem is a line the fake catalogue prices at quotationtest.DefaultPrice (MRP ₹100, list ₹90,
// GST 5%, HSN 30049099): ten units, no discount.
func sampleItem() command.QuotationLine {
	return command.QuotationLine{ProductID: uuid.NewString(), Quantity: 10}
}

// newCreateQuote is the create handler over the fake catalogue, the default policy and a customer
// standard of 30 days.
func newCreateQuote(quotes quotation.Repository, numbers documentnumber.Allocator) command.CreateQuotationHandler {
	return command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, quotationtest.NewFakeCatalog(), quotationtest.Policy{}, quotationtest.SupplyStates{}, std30(), now, qID)
}

// newApproveQuote is the conversion handler with no approval requests, the default policy and
// every customer lead unassigned (the order is credited to its creator).
func newApproveQuote(quotes quotation.Repository, orders order.Repository, numbers documentnumber.Allocator) command.ApproveQuotationHandler {
	return newApproveQuoteSelling(quotes, orders, numbers, noSellers)
}

// newApproveQuoteSelling is newApproveQuote with the given seller resolver.
func newApproveQuoteSelling(quotes quotation.Repository, orders order.Repository, numbers documentnumber.Allocator, sellers command.SellerResolver) command.ApproveQuotationHandler {
	return command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvaltest.NewFakeRepository(), numbers, quotationtest.Policy{}, sellers, now, oID)
}

// TestOrderFulfilmentLifecycle drives the full saga path through the command
// handlers against fakes: quote → approve(+order) → token → confirm → pack →
// invoice(gapless number) → dispatch → delivered → complete, asserting state +
// the enriched events the saga depends on.
func TestOrderFulfilmentLifecycle(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := t.Context()

	quotes := quotationtest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	invoices := invoicetest.NewFakeRepository()
	payments := paymenttest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	enq := &fakeEnqueuer{}
	uow := fakeUoW{}

	// Create + approve quotation → order seeded.
	numbers := documentnumbertest.NewFakeAllocator()
	createQuote := newCreateQuote(quotes, numbers)
	customerLead := uuid.NewString()
	quoteID, err := createQuote.Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: customerLead,
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	})
	require.NoError(t, err)

	approve := newApproveQuote(quotes, orders, numbers)
	appr, err := approve.Handle(ctx, command.ApproveQuotationCommand{
		TenantID: tid, QuotationID: quoteID, ApprovedByMembership: actor,
	})
	require.NoError(t, err)
	orderID := appr.OrderID

	// Token payment → token_paid.
	token := command.NewRecordTokenPaymentHandler(uow, &fakeMoneyLock{}, orders, payments, now, payID)
	require.NoError(t, token.Handle(ctx, command.RecordTokenPaymentCommand{
		TenantID: tid, OrderID: orderID, Method: "upi", AmountPaise: 25000, RecordedByMembership: actor,
	}))

	// Confirm → confirmed + OrderConfirmedV1.
	confirm := confirmWithoutCredit(uow, orders, enq)
	_, err = confirm.Handle(ctx, command.ConfirmOrderCommand{
		TenantID: tid, OrderID: orderID, ConfirmedByMembership: actor,
	})
	require.NoError(t, err)

	// Pack → packed + OrderPackedV1.
	pack := command.NewPackOrderHandler(uow, orders, enq, stockFresh(), now)
	require.NoError(t, pack.Handle(ctx, command.PackOrderCommand{
		TenantID: tid, OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, PackedByMembership: actor,
	}))
	// The packed event carries the order's customer lead: Dispatch stores it on the note (RG2-I2).
	packed, ok := enq.events[len(enq.events)-1].(integrationevents.OrderPackedV1)
	require.True(t, ok, "the pack enqueues OrderPackedV1")
	require.Equal(t, customerLead, packed.CustomerLeadID)

	// Invoice → invoiced + gapless number.
	invoiceOrder := command.NewInvoiceOrderHandler(uow, orders, invoices, alloc, invoiceDeps(stockFresh()), now, invID)
	invRes, err := invoiceOrder.Handle(ctx, command.InvoiceOrderCommand{
		TenantID: tid, OrderID: orderID, IssuedByMembership: actor, Author: invoice.Issuer{MembershipID: actor},
	})
	require.NoError(t, err)
	require.Equal(t, "INV/2026-27/00001", invRes.NumberDisplay)
	// The due date is the business date plus the 30-day terms, written once on the invoice.
	issued, err := invoices.GetByID(ctx, tid, invRes.InvoiceID)
	require.NoError(t, err)
	require.Equal(t, 30, issued.TermsDays())
	require.Equal(t, now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 30), issued.DueOn())

	// Consignment note created (saga) → linked, the order still invoiced.
	attach := command.NewAttachConsignmentHandler(orders)
	noteID := uuid.NewString()
	require.NoError(t, attach.Handle(ctx, command.AttachConsignmentCommand{
		TenantID: tid, OrderID: orderID, ConsignmentNoteID: noteID,
	}))
	linked, err := orders.GetByID(ctx, tid, orderID)
	require.NoError(t, err)
	require.Equal(t, order.StateInvoiced, linked.State(), "linking the note is not a shipment")

	// The goods leave: the saga's start and confirm handlers → dispatched.
	dispatchRequests := dispatchrequesttest.NewFakeRepository()
	attempt := dispatchrequest.ID(uuid.NewString())
	require.NoError(t, command.NewStartDispatchHandler(uow, orders, dispatchRequests, enq, now).Handle(ctx, command.StartDispatchCommand{
		TenantID: tid, AttemptID: attempt, OrderID: orderID, ConsignmentNoteID: noteID, RequestedBy: actor,
	}))
	require.NoError(t, command.NewConfirmDispatchHandler(uow, orders, dispatchRequests, enq, now).Handle(ctx, command.ConfirmDispatchCommand{TenantID: tid, AttemptID: attempt}))

	// Delivered (saga) → delivered, then complete.
	deliver := command.NewMarkOrderDeliveredHandler(orders, now)
	require.NoError(t, deliver.Handle(ctx, command.MarkOrderDeliveredCommand{
		TenantID: tid, OrderID: orderID, TransitionedByMembership: actor,
	}))
	complete := command.NewCompleteOrderHandler(orders, now)
	require.NoError(t, complete.Handle(ctx, command.CompleteOrderCommand{
		TenantID: tid, OrderID: orderID, TransitionedByMembership: actor,
	}))

	final, err := orders.GetByID(ctx, tid, orderID)
	require.NoError(t, err)
	require.Equal(t, order.StateComplete, final.State())
	require.NotEmpty(t, final.InvoiceID())

	// The saga's enriched events were enqueued.
	require.True(t, hasEvent(enq.events, integrationevents.TopicOrderConfirmedV1))
	require.True(t, hasEvent(enq.events, integrationevents.TopicOrderPackedV1))
}

// TestCancelOrder cancels an approved order and confirms the terminal state.
func TestCancelOrder(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := t.Context()
	quotes := quotationtest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()

	numbers := documentnumbertest.NewFakeAllocator()
	quoteID, err := newCreateQuote(quotes, numbers).Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	})
	require.NoError(t, err)
	appr, err := newApproveQuote(quotes, orders, numbers).Handle(ctx, command.ApproveQuotationCommand{
		TenantID: tid, QuotationID: quoteID, ApprovedByMembership: actor,
	})
	require.NoError(t, err)

	require.NoError(t, command.NewCancelOrderHandler(orders, now).Handle(ctx, command.CancelOrderCommand{
		TenantID: tid, OrderID: appr.OrderID, Reason: "customer withdrew", CancelledByMembership: actor,
	}))
	got, err := orders.GetByID(ctx, tid, appr.OrderID)
	require.NoError(t, err)
	require.Equal(t, order.StateCancelled, got.State())
}

// TestCompensateOrderCancellation pins the cancel-compensation command: an
// invoiced-state cancel mints a cancellation note for the invoice grand
// total; a replay is an idempotent no-op; non-reversal prior states mint
// nothing.
func TestCompensateOrderCancellation(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	ctx := t.Context()
	invoices := invoicetest.NewFakeRepository()
	creditNotes := creditnotetest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	uow := fakeUoW{}
	lockOrders := ordertest.NewFakeRepository()
	orderID := seedOrderRow(t, lockOrders, tid)

	// Seed the invoice the compensation reverses.
	num, err := alloc.Allocate(ctx, tid, "2026-27", "invoice")
	require.NoError(t, err)
	inv, err := invoice.New(invoice.NewInput{
		TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		ID: invID(), TenantID: tid, OrderID: orderID, Number: num,
		LineItems: []quotation.LineItem{{
			ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitSalePaise: 90000, GstRateBps: 1800, HSN: "3004",
		}},
		Totals:  quotation.Totals{SubtotalPaise: 90000, Tax: quotation.Tax{CGST: 8100, SGST: 8100}, GrandTotalPaise: 106200},
		TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
		IssuedAt: now(), Issuer: invoice.Issuer{MembershipID: actor},
	})
	require.NoError(t, err)
	require.NoError(t, invoices.Add(ctx, inv))

	mint := command.NewMintCreditNoteHandler(uow, &fakeMoneyLock{}, lockOrders, command.MintCreditNoteDeps{CreditNotes: creditNotes, Invoices: invoices, Allocator: alloc, Now: now, NewCreditNoteID: cnID})
	h := command.NewCompensateOrderCancellationHandler(invoices, creditNotes, mint)

	cmd := command.CompensateOrderCancellationCommand{
		TenantID: tid, OrderID: orderID, PriorState: order.StateInvoiced,
		Reason: "customer withdrew", IssuedByMembership: actor,
	}
	res, err := h.Handle(ctx, cmd)
	require.NoError(t, err)
	require.True(t, res.Minted)
	require.NotEmpty(t, res.CreditNoteID.String())
	notes, err := creditNotes.ListByInvoice(ctx, tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, int64(106200), notes[0].AmountPaise())

	// Replay → no error, nothing new.
	res, err = h.Handle(ctx, cmd)
	require.NoError(t, err)
	require.False(t, res.Minted)

	// Prior states outside the reversal window mint nothing.
	for _, prior := range []order.State{order.StateTokenPaid, order.StateDelivered} {
		res, err = h.Handle(ctx, command.CompensateOrderCancellationCommand{
			TenantID: tid, OrderID: order.ID(uuid.NewString()), PriorState: prior,
			Reason: "x", IssuedByMembership: actor,
		})
		require.NoError(t, err)
		require.False(t, res.Minted)
	}
}

// TestMintCreditNote mints a cancellation note with a gapless CN number.
func TestMintCreditNote(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	ctx := t.Context()
	creditNotes := creditnotetest.NewFakeRepository()
	invoices := invoicetest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	uow := fakeUoW{}
	inv := seedInvoice(t, invoices, orders, alloc, tid, 100800)

	res, err := command.NewMintCreditNoteHandler(uow, &fakeMoneyLock{}, orders, command.MintCreditNoteDeps{CreditNotes: creditNotes, Invoices: invoices, Allocator: alloc, Now: now, NewCreditNoteID: cnID}).Handle(ctx, command.MintCreditNoteCommand{
		TenantID: tid, InvoiceID: inv.ID(), Kind: "cancellation_note",
		Reason: "order cancelled post-invoice", Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: 100800}}, IssuedByMembership: membership.ID(uuid.NewString()),
	})
	require.NoError(t, err)
	require.Equal(t, "CN/2026-27/00001", res.NumberDisplay)
}

// TestRecordPayment records a balance receipt + rejects a duplicate external
// reference (webhook idempotency).
func TestRecordPayment(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	ctx := t.Context()
	payments := paymenttest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	orderID := seedOrderRow(t, orders, tid)
	h := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments, now, payID)

	res, err := h.Handle(ctx, command.RecordPaymentCommand{
		TenantID: tid, OrderID: orderID,
		Kind: "full", Method: "neft", AmountPaise: 75000,
		ExternalReference: "UTR-1", RecordedByMembership: membership.ID(uuid.NewString()),
	})
	require.NoError(t, err)
	require.NotEmpty(t, res.PaymentID.String())

	_, dupErr := h.Handle(ctx, command.RecordPaymentCommand{
		TenantID: tid, OrderID: orderID,
		Kind: "full", Method: "neft", AmountPaise: 1,
		ExternalReference: "UTR-1", RecordedByMembership: membership.ID(uuid.NewString()),
	})
	require.ErrorIs(t, dupErr, payment.ErrAlreadyExistsForExternalReference)
}

func hasEvent(evs []integrationevents.Event, topic string) bool {
	for _, e := range evs {
		if e.Topic() == topic {
			return true
		}
	}
	return false
}

// WithinTenantTx runs the closure directly: the fake repositories need no real tx.
func (fakeUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}
