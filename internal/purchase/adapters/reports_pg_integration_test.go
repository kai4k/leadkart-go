//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared test database,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	purchasedb "github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"

	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// A note against no bill may return units of an eligible and an ineligible bill at one rate: one row per rate,
// its credit that of the eligible lines, and the eligibility filter splits it.
// SQL-contract: the register's credit columns count a note's eligible lines only.
func TestPurchaseRegisterNotes_ReverseTheCreditOfEligibleLinesOnly(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	line := func(taxable int64, ineligible bool) debitnote.LineInput {
		return debitnote.LineInput{Description: "expired", ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 1,
			RatePaise: taxable, GSTRateBps: 1800, CGSTPaise: taxable * 9 / 100, SGSTPaise: taxable * 9 / 100, ITCIneligible: ineligible}
	}
	note, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), Reason: debitnote.ReasonDamaged, Now: creditNow(),
		Lines: []debitnote.LineInput{line(10_000, false), line(5_000, true)}})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, note) }))
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return notes.UpdateByID(ctx, b.tid, note.ID(), func(d *debitnote.DebitNote) (bool, error) {
			return true, d.Issue(creditNow())
		})
	}))
	read := func(itc *bool) []query.PurchaseRegisterRow {
		rows, err := adapters.NewReader(purchasePool(t), b.tx).PurchaseRegisterNotes(ctx, b.tid, query.PurchaseRegisterFilter{
			From: creditNow().AddDate(0, -1, 0), To: creditNow().AddDate(0, 1, 0),
			Start: creditNow().AddDate(0, -1, 0), End: creditNow().AddDate(0, 1, 0), ITC: itc}, query.PurchaseRegisterAfter{}, 10)
		require.NoError(t, err)
		return rows
	}
	require.Empty(t, read(nil), "no credit is reversed until the supplier's credit note is recorded")
	b.creditedBy(note.ID(), creditNow(), 17_700, debitnote.CreditNoteTax{GSTRateBps: 1800, TaxablePaise: 15_000, CGSTPaise: 1_350, SGSTPaise: 1_350})

	all := read(nil)
	require.Len(t, all, 1)
	require.True(t, all[0].ITCEligible)
	require.EqualValues(t, -2_700, all[0].TaxPaise)
	require.EqualValues(t, -1_800, all[0].ITCPaise)
	require.EqualValues(t, -900, all[0].ITCCGSTPaise)
	yes, no := true, false
	require.EqualValues(t, -10_000, read(&yes)[0].TaxablePaise)
	ineligible := read(&no)
	require.Len(t, ineligible, 1)
	require.EqualValues(t, -5_000, ineligible[0].TaxablePaise)
	require.Zero(t, ineligible[0].ITCPaise)
}

func (b openingBooks) creditedBy(id debitnote.ID, on time.Time, total int64, tax ...debitnote.CreditNoteTax) {
	b.t.Helper()
	require.NoError(b.t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return adapters.NewDebitNoteRepository(purchasePool(b.t), b.tx).UpdateByID(ctx, b.tid, id, func(d *debitnote.DebitNote) (bool, error) {
			return true, d.RecordCreditNote(debitnote.CreditNote{Ref: "CN-1", Date: on, AmountPaise: total, Tax: tax}, creditNow())
		})
	}))
}

// SQL-contract: a cancelled eligible bill reverses its input credit head by head.
func TestPurchaseRegister_ACancelledBillReversesItsCreditByHead(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	bills := adapters.NewBillRepository(purchasePool(t), b.tx)
	x, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), InvoiceNo: "INV-1", BillDate: listDay(10), ITCEligible: true, InvoiceTotalPaise: 11_800,
		Terms: bill.Terms{SupplierState: "29", CompanyState: "29", SupplierRegistered: true, PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100,
			TaxOf: func(taxable int64, rateBps int) (bill.Tax, error) {
				v, err := gsttax.Compute("29", "29", taxable, rateBps)
				return bill.Tax{CGST: v.CGST, SGST: v.SGST, IGST: v.IGST}, err
			}},
		Lines: []bill.LineInput{{GRNID: b.receipt(b.supplier, 1, "DC-1", listDay(10), false).ID().String(), GRNLineNo: 1, Kind: "material", ItemID: ids.NewV7().String(), Qty: 1,
			RatePaise: 10_000, ReferenceRatePaise: 10_000, GSTRateBps: 1800}},
		Now: creditNow()})
	require.NoError(t, err)
	require.NoError(t, bills.Add(ctx, x))
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return bills.UpdateByID(ctx, b.tid, x.ID(), func(v *bill.Bill) (bool, error) {
			return true, v.Cancel("entered twice", b.actor, creditNow())
		})
	}))

	rows, err := adapters.NewReader(purchasePool(t), b.tx).PurchaseRegisterBills(ctx, b.tid, query.PurchaseRegisterFilter{
		From: listDay(1), To: listDay(1).AddDate(1, 0, 0), Start: creditNow().AddDate(0, -1, 0), End: creditNow().AddDate(0, 1, 0)},
		query.PurchaseRegisterAfter{}, 10)

	require.NoError(t, err)
	var got []query.PurchaseRegisterRow
	for _, v := range rows {
		if v.Kind == query.RegisterBillCancellation {
			got = append(got, v)
		}
	}
	require.Len(t, got, 1)
	require.EqualValues(t, -1_800, got[0].ITCPaise)
	require.EqualValues(t, -900, got[0].ITCCGSTPaise)
	require.EqualValues(t, -900, got[0].ITCSGSTPaise)
	require.Zero(t, got[0].ITCIGSTPaise)
}

// SQL-contract: a cancelled note stays where it was issued and is reversed by a second row in the period it was
// cancelled, in the register, its count and the supplier statement.
func TestPurchaseRegisterAndStatement_ReverseACancelledDebitNote(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	note := b.issuedNoteAt(1, creditNow().AddDate(0, 0, -5))
	creditedOn := company.BusinessDay(creditNow()).AddDate(0, 0, -1)
	b.creditedBy(note.ID(), creditedOn, 900, debitnote.CreditNoteTax{GSTRateBps: 0, TaxablePaise: 900})
	cancelledAt := creditNow().AddDate(0, 1, 0)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return notes.UpdateByID(ctx, b.tid, note.ID(), func(d *debitnote.DebitNote) (bool, error) {
			return true, d.Cancel("raised twice", b.actor, cancelledAt)
		})
	}))
	reader := adapters.NewReader(purchasePool(t), b.tx)
	f := query.PurchaseRegisterFilter{From: creditNow().AddDate(0, 0, -2), To: cancelledAt.AddDate(0, 0, 1),
		Start: creditNow().AddDate(0, 0, -2), End: cancelledAt.AddDate(0, 0, 1)}

	rows, err := reader.PurchaseRegisterNotes(ctx, b.tid, f, query.PurchaseRegisterAfter{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byKind := map[string]query.PurchaseRegisterRow{}
	for _, r := range rows {
		byKind[r.Kind] = r
	}
	was, undone := byKind[query.RegisterDebitNote], byKind[query.RegisterDebitNoteCancellation]
	require.EqualValues(t, -900, was.TaxablePaise, "the supplier's figure, not the debit note's 1000")
	require.True(t, company.BusinessDay(was.At).Equal(creditedOn), "dated by the supplier's credit note")
	require.Equal(t, -was.TaxablePaise, undone.TaxablePaise)
	require.Equal(t, -was.TaxPaise, undone.TaxPaise)
	require.Equal(t, -was.ITCPaise, undone.ITCPaise)
	require.True(t, undone.At.Equal(cancelledAt))

	n, err := reader.CountPurchaseRegister(ctx, b.tid, f, false, true, 10)
	require.NoError(t, err)
	require.Equal(t, 2, n)

	var debit, credit int64
	require.NoError(t, b.tx.WithinTenantTx(ctx, tenancy.ID(b.tid), func(ctx context.Context) error {
		tx, ok := pg.TxFromContext(ctx)
		if !ok {
			return errors.New("no transaction on the context")
		}
		stmt, err := purchasedb.New(tx).SupplierStatement(ctx, purchasedb.SupplierStatementParams{
			TenantID: pgconv.PgUUID(uuid.MustParse(b.tid.String())), SupplierID: pgconv.PgUUID(uuid.MustParse(b.supplier.String())),
			CursorCreatedAt: pgtype.Timestamptz{Time: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true},
			CursorID:        pgconv.PgUUID(uuid.MustParse("ffffffff-ffff-ffff-ffff-ffffffffffff")),
			RowLimit:        10, BusinessDayOffsetMinutes: int32(company.BusinessDayOffsetMinutes())})
		for _, r := range stmt {
			switch r.Kind {
			case "debit_note":
				debit = r.DebitPaise
			case query.RegisterDebitNoteCancellation:
				credit = r.CreditPaise
			}
		}
		return err
	}))
	require.Positive(t, debit)
	require.Equal(t, debit, credit)
}
