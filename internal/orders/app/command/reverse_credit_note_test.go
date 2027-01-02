package command_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type reversalFixture struct {
	deps   command.ReverseCreditNoteDeps
	notes  *creditnotetest.FakeRepository
	events *fakeEnqueuer
	tid    tenancy.ID
	inv    *invoice.Invoice
	orders *ordertest.FakeRepository
}

func newReversalFixture(t *testing.T) reversalFixture {
	t.Helper()
	tid := tenancy.ID(uuid.NewString())
	inv := invoice.UnmarshalFromDB(invoice.Snapshot{ID: invID(), TenantID: tid, OrderID: oID(), Buyer: invoice.Buyer{LeadID: uuid.NewString()}})
	invoices := invoicetest.NewFakeRepository()
	require.NoError(t, invoices.Add(t.Context(), inv))
	notes, events := creditnotetest.NewFakeRepository(), &fakeEnqueuer{}
	orders := ordertest.NewFakeRepository()
	require.NoError(t, orders.Add(t.Context(), order.UnmarshalFromDB(order.Snapshot{ID: inv.OrderID(), TenantID: tid, State: order.StateInvoiced})))
	return reversalFixture{
		notes: notes, events: events, tid: tid, inv: inv, orders: orders,
		deps: command.ReverseCreditNoteDeps{NewRequestID: uuid.NewString,
			UOW: fakeUoW{}, Money: &fakeMoneyLock{}, Orders: orders, Restocks: notes, Openings: openingreceivabletest.NewFakeRepository(),
			Notes: command.MintCreditNoteDeps{
				CreditNotes: notes, Invoices: invoices, Allocator: invoicenumbertest.NewFakeAllocator(), Now: now, NewCreditNoteID: cnID, Events: events,
			},
		},
	}
}

func (f reversalFixture) note(t *testing.T, opening openingreceivable.ID, returns ...creditnote.Return) *creditnote.CreditNote {
	t.Helper()
	in := creditnote.NewInput{
		ID: cnID(), TenantID: f.tid, Number: invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 1),
		Kind: invoicenumber.KindCreditNote, Reason: "customer return", IssuedAt: now(), IssuedByMembership: memberid.ID(uuid.NewString()),
		Credit: creditnote.Credit{
			Lines:        []creditnote.Line{{Line: 0, ProductID: uuid.NewString(), HSN: "30049099", TaxablePaise: 100, Units: 1, BilledUnits: 1, Returns: returns}},
			TaxablePaise: 100, AmountPaise: 100,
		},
	}
	if opening == "" {
		in.InvoiceID = f.inv.ID()
	} else {
		in.OpeningReceivableID = opening
	}
	n, err := creditnote.New(in)
	require.NoError(t, err)
	require.NoError(t, f.notes.Add(t.Context(), n))
	return n
}

func (f reversalFixture) reverse(t *testing.T, n *creditnote.CreditNote, superAdmin bool) (command.ReverseCreditNoteResult, error) {
	t.Helper()
	return command.NewReverseCreditNoteHandler(f.deps).Handle(t.Context(), command.ReverseCreditNoteCommand{
		TenantID: f.tid, CreditNoteID: n.ID(), Reason: "wrong bill", ReversedBy: memberid.ID(uuid.NewString()), SuperAdmin: superAdmin,
	})
}

func TestReverseCreditNote_AMoneyNoteIsReversedAtOnceAndOnlyOnce(t *testing.T) {
	t.Parallel()
	f := newReversalFixture(t)
	n := f.note(t, "")

	res, err := f.reverse(t, n, false)

	require.NoError(t, err)
	require.False(t, res.Waiting)
	debit, err := f.notes.GetByID(t.Context(), f.tid, res.DebitNoteID)
	require.NoError(t, err)
	require.Equal(t, n.ID(), debit.ReversesID())
	require.Equal(t, int64(-100), debit.AmountPaise())
	require.Len(t, f.events.events, 1)
	issued, ok := f.events.events[0].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, int64(-100), issued.TaxableValuePaise, "analytics takes the credit back out")

	_, err = f.reverse(t, n, false)
	require.ErrorIs(t, err, creditnote.ErrAlreadyReversed)
}

func TestReverseCreditNote_GoodsLeaveStockBeforeTheDebitNote(t *testing.T) {
	t.Parallel()
	f := newReversalFixture(t)
	n := f.note(t, "", creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable})

	_, err := f.reverse(t, n, false)
	require.ErrorIs(t, err, creditnote.ErrRestockPending, "the goods are not back yet")
	require.True(t, n.Restock().MarkRestocked(now()))

	res, err := f.reverse(t, n, false)
	require.NoError(t, err)
	require.True(t, res.Waiting)
	require.Empty(t, res.DebitNoteID)
	require.Len(t, f.events.events, 1)
	ask, ok := f.events.events[0].(integrationevents.SalesReturnReversalRequestedV1)
	require.True(t, ok)
	require.Equal(t, n.ID().String(), ask.CreditNoteID)
	require.Equal(t, n.Restock().Reversal().RequestID, ask.RequestID)
	require.Len(t, ask.Lines, 1)
	_, err = f.reverse(t, n, false)
	require.ErrorIs(t, err, creditnote.ErrReversalPending)

	finish := command.NewFinishCreditNoteReversalHandler(f.deps)
	cmd := command.CreditNoteReversalAnswerCommand{TenantID: f.tid, CreditNoteID: n.ID(), RequestID: ask.RequestID}
	require.NoError(t, finish.Handle(t.Context(), cmd))
	require.NoError(t, finish.Handle(t.Context(), cmd), "a redelivered answer")

	notes, err := f.notes.ListByInvoice(t.Context(), f.tid, f.inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 2, "one debit note")
	require.True(t, creditnote.IsReversed(notes, n.ID()))
	require.Equal(t, creditnote.Reversal{}, n.Restock().Reversal())
}

func TestReverseCreditNote_ARefusalIsKeptAndTheReversalMayBeAskedAgain(t *testing.T) {
	t.Parallel()
	f := newReversalFixture(t)
	n := f.note(t, "", creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable})
	require.True(t, n.Restock().MarkRestocked(now()))
	_, err := f.reverse(t, n, false)
	require.NoError(t, err)

	require.NoError(t, command.NewRefuseCreditNoteReversalHandler(f.notes).Handle(t.Context(), command.CreditNoteReversalAnswerCommand{
		TenantID: f.tid, CreditNoteID: n.ID(), RequestID: n.Restock().Reversal().RequestID, Refusal: "stock_moved",
	}))

	require.Equal(t, "stock_moved", n.Restock().Reversal().Refusal)
	_, err = f.reverse(t, n, false)
	require.NoError(t, err)
}

// A note on an opening bill was typed against figures no one here can check, so only a SuperAdmin takes it back.
func TestReverseCreditNote_AnOpeningBillNoteNeedsASuperAdmin(t *testing.T) {
	t.Parallel()
	f := newReversalFixture(t)
	billed := int64(1_000)
	bill, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: f.tid, CustomerLeadID: uuid.NewString(), Kind: openingreceivable.KindBill,
		Number: "OLD-1", BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), TermsDays: 30, BillAmountPaise: &billed, OpenPaise: 500,
		ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
	})
	require.NoError(t, err)
	require.NoError(t, f.deps.Openings.AddMany(t.Context(), f.tid, []*openingreceivable.OpeningReceivable{bill}))
	n := f.note(t, bill.ID())

	_, err = f.reverse(t, n, false)
	require.ErrorIs(t, err, command.ErrSuperAdminRequired)

	res, err := f.reverse(t, n, true)
	require.NoError(t, err)
	debit, err := f.notes.GetByID(t.Context(), f.tid, res.DebitNoteID)
	require.NoError(t, err)
	require.Equal(t, bill.ID(), debit.OpeningReceivableID())
}

// LeadKart staff who asked stay the debit note's author after the goods have left stock.
func TestReverseCreditNote_TheOperatorWhoAskedIsTheDebitNotesAuthor(t *testing.T) {
	t.Parallel()
	f := newReversalFixture(t)
	n := f.note(t, "", creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable})
	require.True(t, n.Restock().MarkRestocked(now()))
	operator := uuid.NewString()
	_, err := command.NewReverseCreditNoteHandler(f.deps).Handle(t.Context(), command.ReverseCreditNoteCommand{
		TenantID: f.tid, CreditNoteID: n.ID(), Reason: "wrong bill",
		ReversedBy: memberid.ID(uuid.NewString()), ReversedByOperatorPersonID: operator, SuperAdmin: true,
	})
	require.NoError(t, err)

	require.NoError(t, command.NewFinishCreditNoteReversalHandler(f.deps).Handle(t.Context(), command.CreditNoteReversalAnswerCommand{
		TenantID: f.tid, CreditNoteID: n.ID(), RequestID: n.Restock().Reversal().RequestID,
	}))

	issued, ok := f.events.events[len(f.events.events)-1].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, operator, issued.IssuedByOperatorPersonID)
	require.Empty(t, issued.IssuedByMembershipID)
}

// The goods leave stock for good, so a reason the debit note would refuse is refused before they are asked for.
func TestReverseCreditNote_TheReasonIsCheckedBeforeTheGoodsAreAskedFor(t *testing.T) {
	t.Parallel()
	for name, reason := range map[string]string{"blank": "   ", "too long": strings.Repeat("a", creditnote.MaxReasonChars+1)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReversalFixture(t)
			n := f.note(t, "", creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable})
			require.True(t, n.Restock().MarkRestocked(now()))

			_, err := command.NewReverseCreditNoteHandler(f.deps).Handle(t.Context(), command.ReverseCreditNoteCommand{
				TenantID: f.tid, CreditNoteID: n.ID(), Reason: reason, ReversedBy: memberid.ID(uuid.NewString()),
			})

			require.ErrorIs(t, err, creditnote.ErrInvalid)
			require.Empty(t, f.events.events)
			require.Equal(t, creditnote.Reversal{}, n.Restock().Reversal())
		})
	}
	t.Run("kept trimmed", func(t *testing.T) {
		t.Parallel()
		f := newReversalFixture(t)
		n := f.note(t, "", creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable})
		require.True(t, n.Restock().MarkRestocked(now()))

		_, err := command.NewReverseCreditNoteHandler(f.deps).Handle(t.Context(), command.ReverseCreditNoteCommand{
			TenantID: f.tid, CreditNoteID: n.ID(), Reason: "  wrong bill  ", ReversedBy: memberid.ID(uuid.NewString()),
		})

		require.NoError(t, err)
		require.Equal(t, "wrong bill", n.Restock().Reversal().Reason)
	})
}

// A debit note would make the customer owe again on a bill that no longer stands.
func TestReverseCreditNote_ACancelledBillsNoteStays(t *testing.T) {
	t.Parallel()
	t.Run("a cancelled order, even with no cancellation note", func(t *testing.T) {
		t.Parallel()
		f := newReversalFixture(t)
		n := f.note(t, "")
		require.NoError(t, f.orders.UpdateByID(t.Context(), f.tid, f.inv.OrderID(), func(o *order.Order) (bool, error) {
			*o = *order.UnmarshalFromDB(order.Snapshot{ID: o.ID(), TenantID: f.tid, State: order.StateCancelled})
			return true, nil
		}))

		_, err := f.reverse(t, n, true)

		require.ErrorIs(t, err, creditnote.ErrNotReversible)
		require.Empty(t, f.events.events)
	})
	t.Run("a cancelled opening bill", func(t *testing.T) {
		t.Parallel()
		f := newReversalFixture(t)
		billed := int64(1_000)
		bill, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: f.tid, CustomerLeadID: uuid.NewString(), Kind: openingreceivable.KindBill,
			Number: "OLD-2", BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), TermsDays: 30, BillAmountPaise: &billed, OpenPaise: 500,
			ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
		})
		require.NoError(t, err)
		_, err = bill.Cancel("imported twice", memberid.ID(uuid.NewString()), "", now(), 0)
		require.NoError(t, err)
		require.NoError(t, f.deps.Openings.AddMany(t.Context(), f.tid, []*openingreceivable.OpeningReceivable{bill}))
		n := f.note(t, bill.ID())

		_, err = f.reverse(t, n, true)

		require.ErrorIs(t, err, creditnote.ErrNotReversible)
		require.Empty(t, f.events.events)
	})
}
