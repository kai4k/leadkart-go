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
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// batchesOf answers every batch as one of the product.
type batchesOf string

func (p batchesOf) ProductOfBatch(context.Context, tenancy.ID, string) (string, bool, error) {
	return string(p), true, nil
}

func TestMintOpeningCreditNote(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	openings, notes, events := openingreceivabletest.NewFakeRepository(), creditnotetest.NewFakeRepository(), &fakeEnqueuer{}
	billed := int64(100_000)
	post := func(kind openingreceivable.Kind, open int64) openingreceivable.ID {
		id := openingreceivable.ID(uuid.NewString())
		r, err := openingreceivable.New(openingreceivable.NewInput{
			ID: id, TenantID: tid, CustomerLeadID: uuid.NewString(), Kind: kind, Number: "OLD-" + string(id[:4]),
			BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), TermsDays: 30, BillAmountPaise: &billed, OpenPaise: open,
			ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
		})
		require.NoError(t, err)
		require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{r}))
		return id
	}
	product := uuid.NewString()
	h := command.NewMintOpeningCreditNoteHandler(command.MintOpeningCreditNoteDeps{
		UOW: fakeUoW{}, Money: &fakeMoneyLock{}, Openings: openings, CreditNotes: notes,
		Allocator: invoicenumbertest.NewFakeAllocator(), Catalog: quotationtest.NewFakeCatalog(), Batches: batchesOf(product),
		SupplyStates: quotationtest.SupplyStates{}, Parties: invoicetest.Parties{}, Terms: fakeTerms{offset: 330}, Events: events, Now: now, NewCreditNoteID: cnID,
	})
	mint := func(bill openingreceivable.ID, qty, unit int64) error {
		_, err := h.Handle(t.Context(), command.MintOpeningCreditNoteCommand{
			TenantID: tid, OpeningReceivableID: bill, Reason: "goods came back", IssuedByMembership: memberid.ID(uuid.NewString()),
			Lines: []command.OpeningReturnLine{{
				ProductID: product, UnitTaxablePaise: unit, GSTRateBps: 1800,
				Return: creditnote.Return{BatchID: uuid.NewString(), Qty: qty, Condition: creditnote.ConditionSaleable},
			}},
		})
		return err
	}

	bill := post(openingreceivable.KindBill, 40_000)
	require.NoError(t, mint(bill, 9, 8_000))
	require.Len(t, events.events, 2, "analytics hears of the note, stock of the goods")
	issued, ok := events.events[0].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, int64(72_000), issued.TaxableValuePaise)
	require.NotEmpty(t, issued.CustomerLeadID)
	note, err := notes.GetByID(t.Context(), tid, creditnote.ID(issued.CreditNoteID))
	require.NoError(t, err)
	require.Equal(t, int32(1800), note.Lines()[0].GSTRateBps, "the bill's own rate, not the product's rate today")
	require.Empty(t, issued.InvoiceID)
	require.IsType(t, integrationevents.SalesReturnRequestedV1{}, events.events[1])
	require.ErrorIs(t, mint(bill, 1, 20_000), creditnote.ErrExceedsInvoice, "84,960 noted with tax, 23,600 more passes 100,000")
	require.ErrorIs(t, mint(post(openingreceivable.KindDifference, 40_000), 1, 100), command.ErrOpeningNotBill)
}

// A cancelled bill is owed nothing, so nothing is returned against it: also when the cancel lands while the mint
// waits for the money lock.
func TestMintOpeningCreditNote_ACancelledBillIsRefused(t *testing.T) {
	t.Parallel()
	for _, whileWaiting := range []bool{false, true} {
		tid := tenancy.ID(uuid.NewString())
		openings, notes := openingreceivabletest.NewFakeRepository(), creditnotetest.NewFakeRepository()
		bill, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(),
			Kind: openingreceivable.KindBill, Number: "OLD-1", BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			TermsDays: 30, OpenPaise: 40_000, ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
		})
		require.NoError(t, err)
		require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{bill}))
		cancel := func() {
			require.NoError(t, openings.UpdateByID(t.Context(), tid, bill.ID(), func(r *openingreceivable.OpeningReceivable) (bool, error) {
				return r.Cancel("typed wrong", memberid.ID(uuid.NewString()), "", now(), 0)
			}))
		}
		lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}}
		if whileWaiting {
			lock.then = cancel
		} else {
			cancel()
		}
		product := uuid.NewString()
		h := command.NewMintOpeningCreditNoteHandler(command.MintOpeningCreditNoteDeps{
			UOW: fakeUoW{}, Money: lock, Openings: openings, CreditNotes: notes,
			Allocator: invoicenumbertest.NewFakeAllocator(), Catalog: quotationtest.NewFakeCatalog(), Batches: batchesOf(product),
			SupplyStates: quotationtest.SupplyStates{}, Parties: invoicetest.Parties{}, Terms: fakeTerms{offset: 330}, Events: &fakeEnqueuer{}, Now: now, NewCreditNoteID: cnID,
		})

		_, err = h.Handle(t.Context(), command.MintOpeningCreditNoteCommand{
			TenantID: tid, OpeningReceivableID: bill.ID(), Reason: "goods came back", IssuedByMembership: memberid.ID(uuid.NewString()),
			Lines: []command.OpeningReturnLine{{
				ProductID: product, UnitTaxablePaise: 100, GSTRateBps: 1800,
				Return: creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable},
			}},
		})

		require.ErrorIs(t, err, openingreceivable.ErrCancelled, "cancelled while waiting: %v", whileWaiting)
	}
}

// A bill from before GST 2.0 charged 12%: its goods come back at that rate, and free ones with nothing.
func TestMintOpeningCreditNote_AnOldBillKeepsItsRate(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	openings, notes := openingreceivabletest.NewFakeRepository(), creditnotetest.NewFakeRepository()
	bill, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(),
		Kind: openingreceivable.KindBill, Number: "OLD-12", BillDate: time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC),
		TermsDays: 30, OpenPaise: 40_000, ImportID: uuid.NewString(), Actor: memberid.ID(uuid.NewString()), Now: now(),
	})
	require.NoError(t, err)
	require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{bill}))
	product, events := uuid.NewString(), &fakeEnqueuer{}
	h := command.NewMintOpeningCreditNoteHandler(command.MintOpeningCreditNoteDeps{
		UOW: fakeUoW{}, Money: &fakeMoneyLock{}, Openings: openings, CreditNotes: notes,
		Allocator: invoicenumbertest.NewFakeAllocator(), Catalog: quotationtest.NewFakeCatalog(), Batches: batchesOf(product),
		SupplyStates: quotationtest.SupplyStates{}, Parties: invoicetest.Parties{}, Terms: fakeTerms{offset: 330}, Events: events, Now: now, NewCreditNoteID: cnID,
	})

	res, err := h.Handle(t.Context(), command.MintOpeningCreditNoteCommand{
		TenantID: tid, OpeningReceivableID: bill.ID(), Reason: "goods came back", IssuedByMembership: memberid.ID(uuid.NewString()),
		Lines: []command.OpeningReturnLine{
			{ProductID: product, UnitTaxablePaise: 10_000, GSTRateBps: 1200, Return: creditnote.Return{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable}},
			{ProductID: product, GSTRateBps: 1200, Return: creditnote.Return{BatchID: uuid.NewString(), Qty: 2, Condition: creditnote.ConditionSaleable, Free: true}},
		},
	})

	require.NoError(t, err)
	note, err := notes.GetByID(t.Context(), tid, res.CreditNoteID)
	require.NoError(t, err)
	require.Equal(t, int64(11_200), note.AmountPaise())
}
