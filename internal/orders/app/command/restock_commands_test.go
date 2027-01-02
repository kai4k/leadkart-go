package command_test

import (
	"context"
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
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// restockNote stores an invoice and a credit note on it that takes one unit back.
func restockNote(t *testing.T) (*creditnotetest.FakeRepository, *invoicetest.FakeRepository, *creditnote.CreditNote, string) {
	t.Helper()
	tid, orderID := tenancy.ID(uuid.NewString()), oID()
	inv := invoice.UnmarshalFromDB(invoice.Snapshot{ID: invID(), TenantID: tid, OrderID: orderID})
	invoices := invoicetest.NewFakeRepository()
	require.NoError(t, invoices.Add(t.Context(), inv))
	n, err := creditnote.New(creditnote.NewInput{
		ID: cnID(), TenantID: tid, InvoiceID: inv.ID(), Number: invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 1),
		Kind: invoicenumber.KindCreditNote, Reason: "customer return", IssuedAt: now(), IssuedByMembership: memberid.ID(uuid.NewString()),
		Credit: creditnote.Credit{
			Lines: []creditnote.Line{{
				Line: 0, ProductID: uuid.NewString(), HSN: "30049099", TaxablePaise: 100, Units: 1, BilledUnits: 1,
				Returns: []creditnote.Return{{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable}},
			}},
			TaxablePaise: 100, AmountPaise: 100,
		},
	})
	require.NoError(t, err)
	notes := creditnotetest.NewFakeRepository()
	require.NoError(t, notes.Add(t.Context(), n))
	return notes, invoices, n, orderID.String()
}

func TestMarkRestocked_EndsTheWaitOnce(t *testing.T) {
	t.Parallel()
	notes, _, n, _ := restockNote(t)
	later := now().Add(time.Minute)
	h := command.NewMarkRestockedHandler(notes, func() time.Time { return later })
	cmd := command.MarkRestockedCommand{TenantID: n.TenantID(), CreditNoteID: n.ID()}

	require.NoError(t, h.Handle(context.Background(), cmd))
	require.NoError(t, h.Handle(context.Background(), cmd), "a redelivered answer is a no-op")
	require.Equal(t, later, n.Restock().RestockedAt())

	err := h.Handle(context.Background(), command.MarkRestockedCommand{TenantID: n.TenantID(), CreditNoteID: cnID()})
	require.ErrorIs(t, err, creditnote.ErrNotFound)
}

// try-again: restock
func TestResendRestock_AsksInventoryAgainUntilItAnswers(t *testing.T) {
	t.Parallel()
	notes, invoices, n, orderID := restockNote(t)
	events := &fakeEnqueuer{}
	later := now().Add(time.Hour)
	h := command.NewResendRestockHandler(fakeUoW{}, notes, notes, invoices, events, func() time.Time { return later })
	cmd := command.ResendRestockCommand{TenantID: n.TenantID(), CreditNoteID: n.ID()}

	require.NoError(t, h.Handle(t.Context(), cmd))
	require.Equal(t, later, n.Restock().RequestedAt())
	require.Len(t, events.events, 1)
	ask, ok := events.events[0].(integrationevents.SalesReturnRequestedV1)
	require.True(t, ok)
	require.Equal(t, n.ID().String(), ask.CreditNoteID)
	require.Equal(t, orderID, ask.OrderID)
	require.Len(t, ask.Lines, 1)

	require.True(t, n.Restock().MarkRestocked(later))
	require.ErrorIs(t, h.Handle(t.Context(), cmd), command.ErrNothingPending)
	require.Len(t, events.events, 1, "nothing is asked once the goods are back")
}
