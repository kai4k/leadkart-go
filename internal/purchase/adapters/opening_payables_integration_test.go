//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — opening payables in the payables list, ageing, statement and balance, and settled by payments, on real Postgres under RLS.

package adapters_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// openingBooks is one company with one supplier and the purchase adapters over the shared pool.
type openingBooks struct {
	t        *testing.T
	tx       *pg.Transactor
	tid      tenancy.ID
	actor    memberid.ID
	supplier supplier.ID
	openings *adapters.OpeningPayableRepository
	reader   *adapters.Reader
}

func newOpeningBooks(t *testing.T) openingBooks {
	t.Helper()
	pool := purchasePool(t)
	b := openingBooks{t: t, tx: pg.NewTransactor(pool), tid: tenancy.ID(ids.NewV7().String()), actor: memberid.ID(ids.NewV7().String())}
	b.openings, b.reader = adapters.NewOpeningPayableRepository(pool, b.tx), adapters.NewReader(pool, b.tx)
	b.supplier = b.newSupplier()
	return b
}

func (b openingBooks) newSupplier() supplier.ID {
	b.t.Helper()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: b.tid, Actor: b.actor,
		Details: supplier.Details{Name: "Carton Co " + ids.NewV7().String()[:8], Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 30},
		Now:     time.Now().UTC()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewSupplierRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), s))
	return s.ID()
}

// post posts what the company owed the supplier at the cut-over, due on due (negative: an advance paid).
func (b openingBooks) post(sup supplier.ID, number, due string, open int64) openingpayable.ID {
	b.t.Helper()
	kind := openingpayable.KindBill
	if number == "" {
		kind = openingpayable.KindDifference
	}
	dueOn, err := time.Parse(time.DateOnly, due)
	require.NoError(b.t, err)
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: sup.String(), Kind: kind, Number: number,
		BillDate: dueOn.AddDate(0, 0, -30), DueOn: dueOn, TermsDays: 30, OpenPaise: open, ImportID: ids.NewV7().String(),
		Actor: b.actor, Now: time.Now().UTC(),
	})
	require.NoError(b.t, err)
	require.NoError(b.t, b.openings.AddMany(b.t.Context(), b.tid, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// bill records one received and billed purchase of totalPaise from the company's supplier, dated billDate.
func (b openingBooks) bill(billDate time.Time, totalPaise int64) *bill.Bill {
	t := b.t
	t.Helper()
	grn, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), SupplierRef: "DC-1", ReceivedOn: billDate, Now: time.Now().UTC(),
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 100}}})
	require.NoError(t, err)
	require.NoError(t, adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx).Add(t.Context(), grn))
	bl, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), InvoiceNo: "INV/0042", BillDate: billDate, InvoiceTotalPaise: totalPaise,
		Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
		Lines: []bill.LineInput{{GRNID: grn.ID().String(), GRNLineNo: 1, Kind: "material", ItemID: ids.NewV7().String(), Qty: 100, RatePaise: 100, ReferenceRatePaise: 100}},
		Now:   time.Now().UTC()})
	require.NoError(t, err)
	require.NoError(t, adapters.NewBillRepository(purchasePool(t), b.tx).Add(t.Context(), bl))
	return bl
}

// An opening payable is listed and aged like a bill: due 2026-05-10 and read on 2026-06-20 it is 41 days
// past due (31-60), kind opening_bill, its old number as the invoice number; the not-yet-due one is not due;
// an advance paid is never listed or aged.
func TestPayables_OpeningPayableIsListedAndAged(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	late := b.post(b.supplier, "OLD-7", "2026-05-10", 80_000)
	notDue := b.post(b.supplier, "OLD-8", "2026-07-01", 20_000)
	b.post(b.supplier, "", "2026-04-01", -15_000)
	today := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)

	page, err := adapters.BillReader{Reader: b.reader}.Payables(t.Context(), b.tid, query.PayablesFilter{Today: today}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 2, "the advance is not listed")
	first := page.Items[0]
	require.Equal(t, query.PayableOpeningBill, first.Kind)
	require.Equal(t, late.String(), first.ID)
	require.Equal(t, "OLD-7", first.InvoiceNo)
	require.Zero(t, first.Number)
	require.Equal(t, int64(80_000), first.OutstandingPaise)
	require.Equal(t, 41, first.DaysPastDue)
	require.Equal(t, notDue.String(), page.Items[1].ID)

	bucket := query.PayablesFilter{Today: today, Bucket: "31_60"}
	require.True(t, bucket.ResolveBucket())
	page, err = adapters.BillReader{Reader: b.reader}.Payables(t.Context(), b.tid, bucket, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, late.String(), page.Items[0].ID)

	ageing, err := adapters.BillReader{Reader: b.reader}.Ageing(t.Context(), b.tid, today)
	require.NoError(t, err)
	require.Equal(t, query.Bucket{Count: 1, AmountPaise: 80_000}, ageing.Days31To60)
	require.Equal(t, query.Bucket{Count: 1, AmountPaise: 20_000}, ageing.NotDue)
	require.Zero(t, ageing.Over60.Count, "the advance is never aged")

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, ledger.Items, 3)
	byNumber := map[string]query.LedgerRow{}
	for _, r := range ledger.Items {
		require.Equal(t, query.PayableOpeningBill, r.Kind)
		byNumber[r.DocNumber] = r
	}
	require.Equal(t, int64(80_000), byNumber["OLD-7"].CreditPaise, "owed is a credit to the supplier")
	require.Equal(t, int64(15_000), byNumber[""].DebitPaise, "an advance paid is a debit")

	other := newOpeningBooks(t)
	page, err = adapters.BillReader{Reader: other.reader}.Payables(t.Context(), other.tid, query.PayablesFilter{Today: today}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Empty(t, page.Items, "another company sees none of it")
}

// Task 9 review m6: the payables list merges bills and opening payables on one (due_on, id) keyset; paged
// one row at a time over a bill and two openings due the same day it lists each once and skips none.
func TestPayables_PagesOverBillsAndOpeningsDueTheSameDay(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	billDate := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	bl := b.bill(billDate, 10_000)
	due := bl.DueOn().Format(time.DateOnly)
	want := []string{bl.ID().String(), b.post(b.supplier, "OLD-1", due, 20_000).String(), b.post(b.supplier, "OLD-2", due, 30_000).String()}

	var got []string
	page := query.Page{PageSize: 1}
	for range len(want) {
		p, err := adapters.BillReader{Reader: b.reader}.Payables(t.Context(), b.tid, query.PayablesFilter{Today: billDate}, page)
		require.NoError(t, err)
		require.Len(t, p.Items, 1)
		got = append(got, p.Items[0].ID)
		if len(got) == len(want) {
			require.False(t, p.HasMore, "the last row ends the list")
			break
		}
		require.True(t, p.HasMore)
		page.Cursor, err = pagination.Decode(p.NextCursor, pagination.BindTenant(pagination.ListPurchasePayables, b.tid))
		require.NoError(t, err)
	}
	require.ElementsMatch(t, want, got, "each row once, none skipped")
}

// What the company paid a supplier before the cut-over stands on account in the supplier's balance; what
// it owed is outstanding.
func TestSupplierBalance_OpeningAdvanceIsOnAccount(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	b.post(b.supplier, "OLD-1", "2026-05-10", 50_000)
	b.post(b.supplier, "", "2026-04-01", -12_000)
	outstanding, onAccount, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, int64(50_000), outstanding)
	require.Equal(t, int64(12_000), onAccount)
}

// A payment's allocation settles an opening payable under its lock, in the payment's transaction; never
// more than it owes, never an advance, never one of another supplier, and a refusal writes nothing. An
// advance held on account is applied to one too.
func TestRecordPayment_AllocatesToAnOpeningPayable(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	op := b.post(b.supplier, "OLD-1", "2026-05-10", 50_000)
	advance := b.post(b.supplier, "", "2026-04-01", -12_000)
	pool := purchasePool(t)
	payments := adapters.NewPaymentRepository(pool, b.tx)
	bills := adapters.NewBillRepository(pool, b.tx)
	record := command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), payments, adapters.NewCreditApplicationRepository(pool, b.tx), bills, b.openings,
		adapters.NewSupplierRepository(pool, b.tx), adapters.PaymentReader{Reader: b.reader}, adapters.NewDocumentNumberAllocator(pool), time.Now,
		func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)
	pay := func(sup supplier.ID, amount int64, lines ...creditapplication.Line) (command.RecordPaymentResult, error) {
		return record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor}, SupplierID: sup.String(),
			AmountPaise: amount, Method: payment.MethodNEFT, PaidOn: time.Now().UTC(), Applications: lines})
	}

	out, err := pay(b.supplier, 40_000, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: op.String(), AmountPaise: 30_000})
	require.NoError(t, err)
	got, err := b.openings.GetByID(t.Context(), b.tid, op)
	require.NoError(t, err)
	require.Equal(t, int64(30_000), got.PaidPaise())
	require.Equal(t, int64(20_000), got.OutstandingPaise())
	require.Equal(t, int64(1), got.Version())
	stored, err := payments.GetByID(t.Context(), b.tid, out.PaymentID)
	require.NoError(t, err)
	require.Equal(t, int64(10_000), stored.OnAccountPaise())
	atEntry, err := adapters.NewCreditApplicationRepository(pool, b.tx).ListLiveBySource(t.Context(), b.tid, out.PaymentID.String())
	require.NoError(t, err)
	require.Len(t, atEntry, 1, "the payment's application at entry is written in its transaction")
	require.Equal(t, op.String(), atEntry[0].TargetID())
	require.Equal(t, int64(30_000), atEntry[0].AmountPaise())

	_, err = pay(b.supplier, 20_001, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: op.String(), AmountPaise: 20_001})
	require.ErrorIs(t, err, openingpayable.ErrExceedsOutstanding)
	_, err = pay(b.supplier, 1, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: advance.String(), AmountPaise: 1})
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen, "an advance paid owes nothing")
	_, err = pay(b.newSupplier(), 1, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: op.String(), AmountPaise: 1})
	require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
	_, err = pay(b.supplier, 1, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: ids.NewV7().String(), AmountPaise: 1})
	require.ErrorIs(t, err, openingpayable.ErrNotFound)
	got, err = b.openings.GetByID(t.Context(), b.tid, op)
	require.NoError(t, err)
	require.Equal(t, int64(20_000), got.OutstandingPaise(), "nothing written by a refusal")

	outstanding, onAccount, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, int64(20_000), outstanding)
	require.Equal(t, int64(22_000), onAccount, "the payment's advance and the opening advance both stand on account")
}

// An import LeadKart staff run inside the company's operator scope names the operator's person, not a
// membership (ADR 0080, preflight H1).
func TestOpeningPayables_AStaffImportNamesTheOperator(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	operator := ids.NewV7().String()
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: openingpayable.KindBill,
		Number: "OLD-9", BillDate: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), TermsDays: 15, OpenPaise: 9_000,
		ImportID: ids.NewV7().String(), OperatorPersonID: operator, Now: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{o}))
	got, err := b.openings.GetByID(t.Context(), b.tid, o.ID())
	require.NoError(t, err)
	require.Empty(t, got.CreatedBy())
	require.Equal(t, operator, got.OperatorPersonID())
	require.Equal(t, "2026-04-16", got.DueOn().Format(time.DateOnly))
	_, err = b.openings.GetByID(t.Context(), tenancy.ID(ids.NewV7().String()), o.ID())
	require.ErrorIs(t, err, openingpayable.ErrNotFound)
}

// Preflight M4: the due-bill alert reads an open opening payable as a bill due, keyed by its own id; a
// company whose only open purchase work is an opening payable is scanned; an advance paid is never due.
func TestDueScan_ListsAnOpenOpeningPayable(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	late := b.post(b.supplier, "OLD-7", "2026-05-10", 80_000)
	b.post(b.supplier, "", "2026-04-01", -15_000)
	b.post(b.supplier, "OLD-9", "2026-09-01", 5_000) // due after the window
	repo := adapters.NewDueScanRepository(purchasePool(t), b.tx)
	tid := uuid.MustParse(b.tid.String())

	tenants, err := repo.ListTenants(t.Context())
	require.NoError(t, err)
	require.Contains(t, tenants, tid)

	due, err := repo.ListDueBills(t.Context(), tid, time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, late.String(), due[0].OpeningPayableID.String())
	require.Equal(t, uuid.Nil, due[0].BillID)
	require.Equal(t, "OLD-7", due[0].InvoiceNo)
	require.Empty(t, due[0].Number)
	require.Equal(t, b.supplier.String(), due[0].SupplierID.String())
	require.Equal(t, int64(80_000), due[0].OutstandingPaise)
}

// A due opening bill without a number carries its kind and bill date, and every due row what stands to the
// company's credit with its supplier, exactly the supplier balance's on_account_paise (lane OA round 1,
// review N-1): its on-account payments, an opening advance and a supplier payment's unapplied advance.
func TestDueScan_CarriesANumberlessBillsDateAndTheSuppliersMoneyOnAccount(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: openingpayable.KindBill,
		BillDate: billDate, TermsDays: 30, OpenPaise: 30_000, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{o}))
	b.post(b.supplier, "OLD-7", "2026-05-20", 10_000)
	_, err = b.onAccount(b.supplier, "PMT-1", "2026-03-05", -7_000)
	require.NoError(t, err)
	_, err = b.onAccount(b.supplier, "", "2026-03-06", -2_000)
	require.NoError(t, err)
	_, err = b.onAccount(b.newSupplier(), "", "2026-03-06", -4_000) // another supplier's
	require.NoError(t, err)
	b.post(b.supplier, "", "2026-04-01", -15_000) // an opening advance
	pool := purchasePool(t)
	_, err = command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx), adapters.PaymentReader{Reader: b.reader},
		adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID).
		Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid,
			Actor: b.actor, SupplierID: b.supplier.String(), AmountPaise: 6_000, Method: payment.MethodNEFT, PaidOn: time.Now().UTC()}) // an advance, applied to nothing
	require.NoError(t, err)
	_, onAccount, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, int64(30_000), onAccount)
	repo := adapters.NewDueScanRepository(pool, b.tx)

	due, err := repo.ListDueBills(t.Context(), uuid.MustParse(b.tid.String()), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, due, 2)
	require.Equal(t, o.ID().String(), due[0].OpeningPayableID.String())
	require.Equal(t, "bill", due[0].OpeningKind)
	require.Equal(t, billDate, due[0].BillDate)
	require.Equal(t, onAccount, due[0].SupplierOnAccountPaise)
	require.Empty(t, due[1].OpeningKind, "a numbered bill is named by its number")
	require.Equal(t, onAccount, due[1].SupplierOnAccountPaise)
}

// An opening payable is posted once per natural key (final review I1): a bill per (supplier, number,
// bill date), a difference per supplier. ListIDsByKey answers the posted ones by key; a second entry of
// a key is ErrDuplicate and posts nothing.
func TestOpeningPayables_ANaturalKeyIsPostedOnce(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	other := b.newSupplier()
	bill := b.post(b.supplier, "OLD-7", "2026-05-10", 80_000)
	advance := b.post(b.supplier, "", "2026-04-01", -15_000)
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)

	billKey := openingpayable.KeyOf(b.supplier.String(), openingpayable.KindBill, "OLD-7", billDate)
	diffKey := openingpayable.KeyOf(b.supplier.String(), openingpayable.KindDifference, "", time.Time{})
	got, err := b.openings.ListIDsByKey(b.t.Context(), b.tid, []openingpayable.Key{billKey, diffKey,
		openingpayable.KeyOf(b.supplier.String(), openingpayable.KindBill, "OLD-7", billDate.AddDate(1, 0, 0)),
		openingpayable.KeyOf(other.String(), openingpayable.KindDifference, "", time.Time{})})
	require.NoError(t, err)
	require.Equal(t, map[openingpayable.Key]openingpayable.ID{billKey: bill, diffKey: advance}, got)

	none, err := b.openings.ListIDsByKey(b.t.Context(), tenancy.ID(ids.NewV7().String()), []openingpayable.Key{billKey})
	require.NoError(t, err)
	require.Empty(t, none, "another company holds none of them")

	for name, again := range map[string]struct{ number, due string }{
		"the bill again":     {"OLD-7", "2026-05-10"},
		"another difference": {"", "2026-06-01"},
	} {
		dueOn, err := time.Parse(time.DateOnly, again.due)
		require.NoError(t, err)
		kind := openingpayable.KindBill
		if again.number == "" {
			kind = openingpayable.KindDifference
		}
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: kind,
			Number: again.number, BillDate: dueOn.AddDate(0, 0, -30), DueOn: dueOn, TermsDays: 30, OpenPaise: 1_000,
			ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
		})
		require.NoError(t, err)
		require.ErrorIs(t, b.openings.AddMany(b.t.Context(), b.tid, []*openingpayable.OpeningPayable{o}), openingpayable.ErrDuplicate, name)
	}
	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, ledger.Items, 2, "nothing posted twice")
}

// landed is an opening payable an import landed from the row keyed key, of the supplier sup, as the
// natural key number and bill date name it.
func (b openingBooks) landed(sup supplier.ID, imp uuid.UUID, key, number string) *openingpayable.OpeningPayable {
	b.t.Helper()
	o, err := openingpayable.NewImported(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: sup.String(), Kind: openingpayable.KindBill, Number: number,
		BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), TermsDays: 30, OpenPaise: 90_000, Actor: b.actor, Now: time.Now().UTC(),
	}, bulkimport.Origin{ImportID: imp, SourceKey: key})
	require.NoError(b.t, err)
	return o
}

// postedOf is the opening_payables_posted events of one company in the outbox, in order.
func postedOf(t *testing.T, tid tenancy.ID) []integrationevents.OpeningPayablesPostedV1 {
	t.Helper()
	var out []integrationevents.OpeningPayablesPostedV1
	for _, r := range messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, purchasePool(t)), integrationevents.Topic) {
		var ev integrationevents.OpeningPayablesPostedV1
		if err := json.Unmarshal(r.Message.Payload, &ev); err != nil || len(ev.Items) == 0 || ev.Items[0].PayableID == uuid.Nil ||
			ev.TenantIDClaim.String() != tid.String() {
			continue // not this company's, or another topic's event sharing the outbox
		}
		out = append(out, ev)
	}
	return out
}

// An import's entries carry the key they landed under, unique per company, beside the natural key (a bill
// is its supplier, number and date): either clash refuses the whole chunk, with its own sentinel; the
// chunk's Registered events leave as one batched event.
func TestOpeningPayableRepository_SourceKeyAndNaturalKeyUnique(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	imp := uuid.New()
	a, c := b.landed(b.supplier, imp, "B1", "INV-1"), b.landed(b.supplier, imp, "B2", "INV-2")
	require.NoError(t, b.openings.AddMany(ctx, b.tid, []*openingpayable.OpeningPayable{a, c}))

	got, err := b.openings.GetByID(ctx, b.tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, &bulkimport.Origin{ImportID: imp, SourceKey: "B1"}, got.Origin(), "the key travels on the record")
	byKey, err := b.openings.ListIDsBySourceKeys(ctx, b.tid, []string{"B1", "B2", "B3"})
	require.NoError(t, err)
	require.Equal(t, map[string]openingpayable.Keyed{"B1": {ID: a.ID(), ImportID: imp}, "B2": {ID: c.ID(), ImportID: imp}}, byKey)
	none, err := b.openings.ListIDsBySourceKeys(ctx, tenancy.ID(ids.NewV7().String()), []string{"B1"})
	require.NoError(t, err)
	require.Empty(t, none, "another company's keys are not this one's")

	fresh := b.landed(b.supplier, uuid.New(), "B9", "INV-9")
	sameKey := b.landed(b.supplier, uuid.New(), "B1", "INV-3")
	require.ErrorIs(t, b.openings.AddMany(ctx, b.tid, []*openingpayable.OpeningPayable{fresh, sameKey}), openingpayable.ErrSourceKeyTaken)
	sameBill := b.landed(b.supplier, uuid.New(), "B4", "INV-1")
	require.ErrorIs(t, b.openings.AddMany(ctx, b.tid, []*openingpayable.OpeningPayable{sameBill}), openingpayable.ErrDuplicate)
	_, err = b.openings.GetByID(ctx, b.tid, fresh.ID())
	require.ErrorIs(t, err, openingpayable.ErrNotFound, "one statement: nothing of a refused chunk is written")

	evs := postedOf(t, b.tid)
	require.Len(t, evs, 1, "one event for the chunk, never one per entry; a refused chunk leaves none")
	require.Equal(t, imp, evs[0].ImportID)
	require.Len(t, evs[0].Items, 2)
	require.Equal(t, a.ID().String(), evs[0].Items[0].PayableID.String())
	require.Equal(t, int64(90_000), evs[0].Items[0].OpenPaise)
}

// onAccount posts an on-account payment to sup: money the company paid that the old books never set
// against a bill, dated date, with the voucher number (optional).
func (b openingBooks) onAccount(sup supplier.ID, number, date string, open int64) (openingpayable.ID, error) {
	b.t.Helper()
	d, err := time.Parse(time.DateOnly, date)
	require.NoError(b.t, err)
	o, err := openingpayable.New(openingpayable.NewInput{
		ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: sup.String(), Kind: openingpayable.KindOnAccount,
		Number: number, BillDate: d, OpenPaise: open, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
	})
	require.NoError(b.t, err)
	return o.ID(), b.openings.AddMany(b.t.Context(), b.tid, []*openingpayable.OpeningPayable{o})
}

// An on-account payment (lane OA) is posted once per (supplier, number, date) when it has a number; two
// without one both stand. It stands on account in the supplier's balance, is never listed, aged or due,
// takes no payment, and the statement names it as what it is.
func TestOpeningPayables_AnOnAccountPaymentIsACreditOnTheSuppliersAccount(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	b.post(b.supplier, "OLD-1", "2026-05-10", 50_000)
	numbered, err := b.onAccount(b.supplier, "PMT-1", "2026-03-05", -7_000)
	require.NoError(t, err)
	_, err = b.onAccount(b.supplier, "PMT-1", "2026-03-05", -1_000)
	require.ErrorIs(t, err, openingpayable.ErrDuplicate, "a voucher is posted once")
	_, err = b.onAccount(b.supplier, "PMT-1", "2026-03-06", -1_000)
	require.NoError(t, err, "another date is another voucher")
	_, err = b.onAccount(b.supplier, "", "2026-03-05", -2_000)
	require.NoError(t, err)
	_, err = b.onAccount(b.supplier, "", "2026-03-05", -2_000)
	require.NoError(t, err, "without a number only the source key protects it")
	_, err = b.onAccount(b.supplier, "OLD-1", "2026-04-10", -500)
	require.NoError(t, err, "a bill of the same number and date is another entry")

	key := openingpayable.KeyOf(b.supplier.String(), openingpayable.KindOnAccount, "PMT-1", time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC))
	unnumbered := openingpayable.KeyOf(b.supplier.String(), openingpayable.KindOnAccount, "", time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC))
	got, err := b.openings.ListIDsByKey(t.Context(), b.tid, []openingpayable.Key{key, unnumbered})
	require.NoError(t, err)
	require.Equal(t, map[openingpayable.Key]openingpayable.ID{key: numbered}, got, "an unnumbered entry has no natural key")

	outstanding, onAccount, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, int64(50_000), outstanding)
	require.Equal(t, int64(7_000+1_000+2_000+2_000+500), onAccount, "the on-account payments stand to the company's credit")

	today := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	page, err := adapters.BillReader{Reader: b.reader}.Payables(t.Context(), b.tid, query.PayablesFilter{Today: today}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 1, "only the bill is listed")
	ageing, err := adapters.BillReader{Reader: b.reader}.Ageing(t.Context(), b.tid, today)
	require.NoError(t, err)
	require.Equal(t, query.Bucket{Count: 1, AmountPaise: 50_000}, ageing.Days31To60)
	require.Zero(t, ageing.Over60.Count+ageing.Days1To15.Count+ageing.Days16To30.Count+ageing.NotDue.Count, "an on-account payment is never aged")
	due, err := adapters.NewDueScanRepository(purchasePool(t), b.tx).ListDueBills(t.Context(), uuid.MustParse(b.tid.String()), today)
	require.NoError(t, err)
	require.Len(t, due, 1, "never due")

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	kinds := map[string]int{}
	for _, r := range ledger.Items {
		kinds[r.Kind]++
		if r.DocID == numbered.String() {
			require.Equal(t, int64(7_000), r.DebitPaise, "a payment made is a debit")
			require.Equal(t, "PMT-1", r.DocNumber)
		}
	}
	require.Equal(t, map[string]int{query.PayableOpeningBill: 1, query.LedgerOpeningOnAccount: 5}, kinds)

	pool := purchasePool(t)
	record := command.NewRecordPaymentHandler(b.tx, adapters.NewSupplierMoneyLock(pool), adapters.NewTargetPartyReader(pool, b.tx), adapters.NewPaymentRepository(pool, b.tx), adapters.NewCreditApplicationRepository(pool, b.tx),
		adapters.NewBillRepository(pool, b.tx), b.openings, adapters.NewSupplierRepository(pool, b.tx), adapters.PaymentReader{Reader: b.reader},
		adapters.NewDocumentNumberAllocator(pool), time.Now, func() payment.ID { return payment.ID(ids.NewV7().String()) }, newApplicationID)
	_, err = record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: b.tid, Actor: b.actor, Author: creditapplication.Author{MembershipID: b.actor}, SupplierID: b.supplier.String(),
		AmountPaise: 100, Method: payment.MethodNEFT, PaidOn: time.Now().UTC(),
		Applications: []creditapplication.Line{{TargetKind: creditapplication.TargetOpening, TargetID: numbered.String(), AmountPaise: 100}}})
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen)
	stored, err := b.openings.GetByID(t.Context(), b.tid, numbered)
	require.NoError(t, err)
	require.Equal(t, int64(-7_000), stored.OutstandingPaise(), "nothing written by a refusal")
}

// A bill without its number (MARG invoice type I; owner 2026-12-14) is posted, incomplete: it has no natural
// key, so two of one supplier on one date both stand and ListIDsByKey answers neither; both are owed.
func TestOpeningPayables_BillsWithoutANumberAllStand(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	numberless := func() *openingpayable.OpeningPayable {
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: openingpayable.KindBill,
			BillDate: billDate, TermsDays: 30, OpenPaise: 30_000, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
		})
		require.NoError(t, err)
		return o
	}
	first, second := numberless(), numberless()
	require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{first}))
	require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{second}), "only the source key protects it")

	got, err := b.openings.ListIDsByKey(t.Context(), b.tid, []openingpayable.Key{first.Key()})
	require.NoError(t, err)
	require.Empty(t, got, "a bill without its number has no natural key")
	stored, err := b.openings.GetByID(t.Context(), b.tid, second.ID())
	require.NoError(t, err)
	require.Empty(t, stored.Number())
	require.Equal(t, first.MissingFields(), stored.MissingFields())

	outstanding, _, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, int64(60_000), outstanding, "both are owed")
}

// A bill imported without its number is filled once (lane OA round 1, owner 2026-12-14): a number the
// supplier's bill of that date holds is ErrDuplicate and changes nothing; a free one is stored with a new
// version, keys the bill from then on and is the payable's number; another number is refused.
func TestOpeningPayables_ABillWithoutANumberIsFilledOnce(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	bill := func(number string) *openingpayable.OpeningPayable {
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: openingpayable.KindBill,
			Number: number, BillDate: billDate, TermsDays: 30, OpenPaise: 30_000, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
		})
		require.NoError(t, err)
		return o
	}
	numberless, taken := bill(""), bill("SB-9")
	require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{numberless, taken}))
	fill := func(number string) error {
		return b.openings.UpdateByID(t.Context(), b.tid, numberless.ID(), func(o *openingpayable.OpeningPayable) (bool, error) {
			return o.FillNumber(number, time.Now())
		})
	}

	require.ErrorIs(t, fill("SB-9"), openingpayable.ErrDuplicate, "the supplier's bill SB-9 of that date")
	got, err := b.openings.GetByID(t.Context(), b.tid, numberless.ID())
	require.NoError(t, err)
	require.Empty(t, got.Number(), "the refused fill changed nothing")

	require.NoError(t, fill("SB-10"))
	got, err = b.openings.GetByID(t.Context(), b.tid, numberless.ID())
	require.NoError(t, err)
	require.Equal(t, "SB-10", got.Number())
	require.Greater(t, got.Version(), numberless.Version())
	require.Empty(t, got.MissingFields())
	keyed, err := b.openings.ListIDsByKey(t.Context(), b.tid, []openingpayable.Key{got.Key()})
	require.NoError(t, err)
	require.Equal(t, map[openingpayable.Key]openingpayable.ID{got.Key(): numberless.ID()}, keyed, "the number keys it now")
	require.ErrorIs(t, fill("SB-11"), completeness.ErrAlreadySet)
}

// AC3b item 5: every payables row carries its supplier's unapplied credit (the credits read's sum), from one aggregate
// read for the page's suppliers: an advance paid shows on the supplier's bills, another supplier's bills show none.
func TestPayables_RowsCarryTheirSuppliersCredit(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	other := b.newSupplier()
	b.post(b.supplier, "SB-1", "2026-07-01", 30_000)
	b.post(b.supplier, "", "2026-07-02", -10_000) // an advance paid: credit to apply
	b.post(other, "SB-2", "2026-07-03", 20_000)
	got, err := adapters.BillReader{Reader: b.reader}.Payables(t.Context(), b.tid, query.PayablesFilter{Today: time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)},
		query.Page{PageSize: 50})
	require.NoError(t, err)
	credit := map[string]int64{}
	for _, r := range got.Items {
		credit[r.SupplierID] = r.SupplierCreditPaise
	}
	require.Equal(t, map[string]int64{b.supplier.String(): 10_000, other.String(): 0}, credit)
}

// The summary's due rows are rows of the payables list: a client reads review, bill date and total on them
// exactly as it does there, for a bill and for an opening payable.
func TestSummary_DueRowsCarryReviewBillDateAndTotal(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	billDate := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	bl := b.bill(billDate, 10_000)
	opening := b.post(b.supplier, "OLD-7", "2026-05-10", 80_000)

	sum, err := adapters.NewSummaryReader(b.reader).Summary(t.Context(), b.tid, billDate, bl.DueOn(), 5, query.SummarySections{Payables: true})
	require.NoError(t, err)
	require.Len(t, sum.Due, 2)

	require.Equal(t, opening.String(), sum.Due[0].ID)
	require.Equal(t, "ok", sum.Due[0].Review)
	require.Equal(t, "2026-04-10", sum.Due[0].BillDate.Format(time.DateOnly))
	require.Equal(t, int64(80_000), sum.Due[0].TotalPaise)

	require.Equal(t, bl.ID().String(), sum.Due[1].ID)
	require.Equal(t, "ok", sum.Due[1].Review)
	require.Equal(t, "2026-05-20", sum.Due[1].BillDate.Format(time.DateOnly))
	require.Equal(t, int64(10_000), sum.Due[1].TotalPaise)
}

// An awaiting order's row carries its state and creation time, as the purchase order list does.
func TestSummary_AwaitingRowsCarryStateAndCreatedAt(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	at := time.Date(2026, 5, 20, 9, 0, 0, 0, time.UTC)
	po, err := purchaseorder.New(purchaseorder.NewInput{ID: purchaseorder.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor, Now: at,
		Details: purchaseorder.Details{SupplierID: b.supplier.String(), Lines: []purchaseorder.LineInput{{Kind: purchaseorder.LineMaterial, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100}}}})
	require.NoError(t, err)
	require.NoError(t, po.Place(company.Parties{}, at))
	require.NoError(t, adapters.NewPurchaseOrderRepository(purchasePool(t), b.tx).Add(t.Context(), po))

	sum, err := adapters.NewSummaryReader(b.reader).Summary(t.Context(), b.tid, at, at, 5, query.SummarySections{Orders: true})
	require.NoError(t, err)
	require.Len(t, sum.Awaiting, 1)
	require.Equal(t, "placed", sum.Awaiting[0].State)
	require.Equal(t, at, sum.Awaiting[0].CreatedAt.UTC())
}
