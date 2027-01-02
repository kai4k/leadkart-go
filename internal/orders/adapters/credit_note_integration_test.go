//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; short
// tenant-scoped txs only.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// seedInvoiceGraph persists the order + invoice the credit-note FK chain
// requires (orders_init now FKs credit_notes→invoices→orders), returning the
// invoice ID. Everything runs in one tenant-scoped UoW.
func seedInvoiceGraph(t *testing.T, tx *pg.Transactor, tid tenancy.ID, actor memberid.ID) invoice.ID {
	t.Helper()
	orders := adapters.NewOrderRepository(ordersPool(t), tx)
	invoices := adapters.NewInvoiceRepository(ordersPool(t), tx)
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))

	o, err := order.New(order.NewInput{NumberSeq: nextDocSeq(),
		ID:                    order.ID(uuid.NewString()),
		TenantID:              tid,
		ApprovedQuotationID:   quotation.ID(uuid.NewString()),
		CustomerLeadID:        quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems:        []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: actor,
		Now:                   nowUTC(),
		TaxRule:               gsttax.Sales{},
		TaxBasis:              quotationtest.Within,
	})
	require.NoError(t, err)

	var invID invoice.ID
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := orders.Add(ctx, o); err != nil {
			return err
		}
		num, err := alloc.Allocate(ctx, tid, nowUTC(), invoicenumber.KindInvoice)
		if err != nil {
			return err
		}
		inv, err := invoice.New(invoice.NewInput{
			Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
			TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			ID: invoice.ID(uuid.NewString()), TenantID: tid, OrderID: o.ID(), Number: num,
			LineItems: o.ConfirmedItems(), TaxBasis: o.TaxBasis(), Totals: o.Totals(),
			Buyer:    invoice.Buyer{LeadID: o.CustomerLeadID().String(), Name: "City Medicos"},
			IssuedAt: nowUTC(), Issuer: invoice.Issuer{MembershipID: actor}, TaxRule: gsttax.Sales{},
		})
		if err != nil {
			return err
		}
		invID = inv.ID()
		return invoices.Add(ctx, inv)
	}))
	// the invoice's money step, as orders.invoice_issued.v1 runs it: its receivable opens under the customer's money lock
	require.NoError(t, command.NewOpenInvoiceReceivableHandler(tx, adapters.NewCustomerAccountRepository(ordersPool(t), tx), adapters.NewReceivableStore(ordersPool(t), tx), tokenMoney(ordersPool(t), tx)).
		Handle(ctx, command.OpenInvoiceReceivableCommand{TenantID: tid, InvoiceID: invID, OrderID: o.ID(), CustomerLeadID: o.CustomerLeadID().String()}))
	return invID
}

// creditOf is a credit of amount paise in total on the invoice's first line, within the state at 5%:
// taxable value plus CGST and SGST of 2.5% each (the remainder of an odd amount is taxable value).
func creditOf(amount int64) creditnote.Credit {
	head := amount / 42
	taxable := amount - 2*head
	return creditnote.Credit{
		Lines: []creditnote.Line{{Line: 0, ProductID: "0190a000-0000-7000-8000-0000000000f1", HSN: "30049099", GSTRateBps: 500,
			TaxablePaise: taxable, Tax: quotation.Tax{CGST: head, SGST: head}, Units: 3, BilledUnits: 2}},
		TaxablePaise: taxable, Tax: quotation.Tax{CGST: head, SGST: head}, AmountPaise: amount,
	}
}

func mintNote(t *testing.T, tx *pg.Transactor, repo *adapters.CreditNoteRepository, tid tenancy.ID, invID invoice.ID, kind invoicenumber.Kind, amount int64) error {
	t.Helper()
	return mintCredit(t, tx, repo, tid, invID, kind, creditOf(amount))
}

func mintCredit(t *testing.T, tx *pg.Transactor, repo *adapters.CreditNoteRepository, tid tenancy.ID, invID invoice.ID, kind invoicenumber.Kind, credit creditnote.Credit) error {
	t.Helper()
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	actor := memberid.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	return tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := lockInvoiceCustomer(ctx, ordersPool(t), tx, tid, invID); err != nil {
			return err
		}
		num, err := alloc.Allocate(ctx, tid, nowUTC(), kind)
		if err != nil {
			return err
		}
		cn, err := creditnote.New(creditnote.NewInput{
			ID: creditnote.ID(uuid.NewString()), TenantID: tid, InvoiceID: invID,
			Number: num, Kind: kind, Reason: "integration test reversal",
			Credit: credit, IssuedAt: nowUTC(), IssuedByMembership: actor,
		})
		if err != nil {
			return err
		}
		return repo.Add(ctx, cn)
	})
}

// TestCreditNoteRepository_RoundTripAndCancellationUniqueness pins:
// (a) the FK chain accepts a real order→invoice→note graph;
// (b) the number components survive the round trip;
// (c) a SECOND cancellation note for the same invoice maps the 23505 on
//
//	uq_orders_credit_notes_cancellation to ErrCancellationAlreadyExists,
//	with the doomed tx's number allocation rolled back (gapless);
//
// (d) credit notes (returns) stack freely and list in issue order.
func TestCreditNoteRepository_RoundTripAndCancellationUniqueness(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	repo := adapters.NewCreditNoteRepository(ordersPool(t), tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)

	// (a)+(b) cancellation note round trip.
	require.NoError(t, mintNote(t, tx, repo, tid, invID, invoicenumber.KindCancellationNote, 94500))
	notes, err := repo.ListByInvoice(t.Context(), tid, invID)
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, invoicenumber.KindCancellationNote, notes[0].Kind())
	require.Equal(t, "CN/26-27/00001", notes[0].Number().String())
	require.Equal(t, int64(94500), notes[0].AmountPaise())
	// GOR-I6: the lines, the taxable value and the heads round-trip
	want := creditOf(94500)
	require.Equal(t, want.Lines, notes[0].Lines())
	require.Equal(t, want.TaxablePaise, notes[0].TaxablePaise())
	require.Equal(t, want.Tax, notes[0].Tax())
	require.Equal(t, int64(0), notes[0].RoundOffPaise())

	// (c) duplicate cancellation rejected with the domain sentinel.
	err = mintNote(t, tx, repo, tid, invID, invoicenumber.KindCancellationNote, 94500)
	require.ErrorIs(t, err, creditnote.ErrCancellationAlreadyExists)

	// (d) credit notes stack; gapless CN sequence reused the rolled-back 2.
	require.NoError(t, mintNote(t, tx, repo, tid, invID, invoicenumber.KindCreditNote, 5000))
	require.NoError(t, mintNote(t, tx, repo, tid, invID, invoicenumber.KindCreditNote, 7000))
	notes, err = repo.ListByInvoice(t.Context(), tid, invID)
	require.NoError(t, err)
	require.Len(t, notes, 3)
	cancelSeqAfterRollback, err := mintNoteSeqProbe(t, tx, tid)
	require.NoError(t, err)
	require.Equal(t, int64(2), cancelSeqAfterRollback, "rolled-back cancellation allocation must not gap the CN sequence")
}

func TestCreditNoteRepository_RestockWaitsUntilInventoryAnswers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tx := pg.NewTransactor(ordersPool(t))
	repo := adapters.NewCreditNoteRepository(ordersPool(t), tx)
	tid := tenancy.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, memberid.ID(uuid.NewString()))
	credit := creditOf(5000)
	credit.Lines[0].Returns = []creditnote.Return{{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable}}
	require.NoError(t, mintCredit(t, tx, repo, tid, invID, invoicenumber.KindCreditNote, credit))

	notes, err := repo.ListByInvoice(ctx, tid, invID)
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.NotNil(t, notes[0].Restock())
	require.False(t, notes[0].Restock().Done())

	at := nowUTC().Truncate(time.Microsecond)
	require.NoError(t, repo.UpdateByID(ctx, tid, notes[0].ID(), func(r *creditnote.Restock) (bool, error) {
		return r.MarkRestocked(at), nil
	}))
	got, err := repo.GetByID(ctx, tid, notes[0].ID())
	require.NoError(t, err)
	require.True(t, got.Restock().Done())
	require.Equal(t, at, got.Restock().RestockedAt())

	// another company's id finds nothing
	err = repo.UpdateByID(ctx, tenancy.ID(uuid.NewString()), notes[0].ID(), func(*creditnote.Restock) (bool, error) { return false, nil })
	require.ErrorIs(t, err, creditnote.ErrNotFound)
}

// errRollbackProbe forces a rollback after observing the next sequence value.
var errRollbackProbe = errors.New("rollback probe")

// mintNoteSeqProbe allocates (and rolls back) the next cancellation-note
// number to observe the sequence position without consuming it.
func mintNoteSeqProbe(t *testing.T, tx *pg.Transactor, tid tenancy.ID) (int64, error) {
	t.Helper()
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	var seq int64
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		n, err := alloc.Allocate(ctx, tid, nowUTC(), invoicenumber.KindCancellationNote)
		if err != nil {
			return err
		}
		seq = n.Seq()
		return errRollbackProbe
	})
	if errors.Is(err, errRollbackProbe) {
		return seq, nil
	}
	return 0, err
}

// lockInvoiceCustomer takes the money lock of the customer of the invoice's order in the transaction on ctx, as every
// money writer does before it writes (a credit note refreshes the invoice's receivable, which checks the lock).
func lockInvoiceCustomer(ctx context.Context, pool *pgxpool.Pool, tx *pg.Transactor, tid tenancy.ID, invID invoice.ID) error {
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	if err != nil {
		return err
	}
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, inv.OrderID())
	if err != nil {
		return err
	}
	return adapters.NewCustomerAccountRepository(pool, tx).LockMoney(ctx, tid, o.CustomerLeadID().String())
}

// Goods a reversed note took back are out with the customer again.
func TestLeadOfOrderReader_AReversedReturnIsNoLongerGoodsReturned(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(ordersPool(t))
	repo := adapters.NewCreditNoteRepository(ordersPool(t), tx)
	reader := adapters.NewOrderLeadReader(ordersPool(t), tx)
	tid := tenancy.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, memberid.ID(uuid.NewString()))
	credit := creditOf(5000)
	credit.Lines[0].Returns = []creditnote.Return{{BatchID: uuid.NewString(), Qty: 1, Condition: creditnote.ConditionSaleable}}
	require.NoError(t, mintCredit(t, tx, repo, tid, invID, invoicenumber.KindCreditNote, credit))
	notes, err := repo.ListByInvoice(t.Context(), tid, invID)
	require.NoError(t, err)
	inv, err := adapters.NewInvoiceRepository(ordersPool(t), tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	returned := func() bool {
		got, err := reader.LeadOfOrder(t.Context(), tid, inv.OrderID().String())
		require.NoError(t, err)
		return got.GoodsReturned
	}
	require.True(t, returned())

	require.NoError(t, tx.WithinTx(tenancy.WithID(t.Context(), tid), pg.TxScopeTenant, func(ctx context.Context) error {
		if err := lockInvoiceCustomer(ctx, ordersPool(t), tx, tid, invID); err != nil {
			return err
		}
		num, err := adapters.NewInvoiceNumberAllocator(ordersPool(t)).Allocate(ctx, tid, nowUTC(), invoicenumber.KindDebitNote)
		if err != nil {
			return err
		}
		debit, err := creditnote.NewReversal(notes[0], creditnote.ReversalInput{
			ID: creditnote.ID(uuid.NewString()), Number: num, Reason: "entered wrongly", IssuedAt: nowUTC(), IssuedByMembership: memberid.ID(uuid.NewString())})
		if err != nil {
			return err
		}
		return repo.Add(ctx, debit)
	}))
	require.False(t, returned())

	// the returns reports net the reversed units out
	docs, err := adapters.NewReportReader(ordersPool(t), tx).ReportNotes(t.Context(), tid, query.StandardReportFilter{
		Start: nowUTC().Add(-time.Hour), End: nowUTC().Add(time.Hour), Limit: 10})
	require.NoError(t, err)
	require.Len(t, docs, 2)
	var units int64
	for _, d := range docs {
		for _, l := range d.Credits {
			for _, r := range l.Returns {
				units += r.Qty
			}
		}
	}
	require.Zero(t, units)
}
