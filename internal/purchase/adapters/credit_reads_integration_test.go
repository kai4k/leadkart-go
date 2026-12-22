//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — the credit reads on real Postgres under RLS: the credit-application lists (each entry
// with its reversal and the numbers of its documents) and a supplier's credits to apply.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// paid records payment number seq of amount to sup, paid on, all of it on account.
func (b openingBooks) paid(sup supplier.ID, seq, amount int64, on time.Time) payment.ID {
	b.t.Helper()
	p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: sup.String(), AmountPaise: amount, Method: payment.MethodNEFT, PaidOn: on, Now: creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, b.underMoneyLock(supplier.ID(p.SupplierID()), func(ctx context.Context) error {
		return adapters.NewPaymentRepository(purchasePool(b.t), b.tx).Add(ctx, p)
	}))
	return p.ID()
}

// shortNote issues debit note number seq of b's supplier for a short supply, naming no bill (issued at once, all of
// it credit to apply: 42,000 paise), written at at.
func (b openingBooks) shortNote(seq int64, at time.Time) *debitnote.DebitNote {
	b.t.Helper()
	d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: b.supplier.String(), Reason: debitnote.ReasonShort, Now: at,
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 10, RatePaise: 4000, GSTRateBps: 500, CGSTPaise: 1000, SGSTPaise: 1000}}})
	require.NoError(b.t, err)
	require.NoError(b.t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return adapters.NewDebitNoteRepository(purchasePool(b.t), b.tx).Add(ctx, d)
	}))
	return d
}

// creditList reads one page of the credit-application list of b's company.
func (b openingBooks) creditList(f query.CreditApplicationFilter, p query.Page) pagination.Page[query.CreditApplicationRow] {
	b.t.Helper()
	page, err := adapters.CreditReader{Reader: b.reader}.ListPage(b.t.Context(), b.tid, f, p)
	require.NoError(b.t, err)
	return page
}

func appIDs(rows []query.CreditApplicationRow) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

// The lists read every entry whole, newest first: a payment applied to a bill and an opening payable, the bill's
// application undone by LeadKart's operator person, and a debit note applied to the opening payable. Each entry
// carries the numbers of its source and target (PAY's and DN's series numbers, the bill's invoice number, the
// opening's own), its reversal or what it reverses, and its author. Another company reads none of it.
func TestCreditApplicationLists_ReadEachEntryWithItsNumbersAndReversal(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	pay := b.paid(b.supplier, 4, 10_000, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	billID := b.billOwing(1, 8_000)
	owed := b.post(b.supplier, "OLD-7", "2026-05-10", 50_000)
	note := b.shortNote(2, time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC))
	member := creditapplication.Author{MembershipID: b.actor}
	apply := func(kind creditapplication.SourceKind, source string, lines ...creditapplication.Line) {
		require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: member, PartyID: b.supplier.String(),
			SourceKind: kind, SourceID: source, Today: creditDay, Lines: lines}))
	}
	apply(creditapplication.SourcePayment, pay.String(),
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: billID.String(), AmountPaise: 3_000},
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: owed.String(), AmountPaise: 2_000})
	toBill := b.creditList(query.CreditApplicationFilter{TargetID: billID.String()}, query.Page{PageSize: 50}).Items
	require.Len(t, toBill, 1)
	operator := ids.NewV7().String()
	_, err := b.reverseCredit(b.tx).Handle(ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
		Author: creditapplication.Author{OperatorPersonID: operator}, ApplicationID: creditapplication.ID(toBill[0].ID), Reason: "wrong bill", Today: creditDay})
	require.NoError(t, err)
	apply(creditapplication.SourceDebitNote, note.ID().String(),
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: owed.String(), AmountPaise: 1_000})

	all := b.creditList(query.CreditApplicationFilter{PartyID: b.supplier.String()}, query.Page{PageSize: 50}).Items
	require.Len(t, all, 4)
	fromNote, reversal := all[0], all[1]
	require.Equal(t, creditapplication.SourceDebitNote, fromNote.SourceKind)
	require.Equal(t, note.ID().String(), fromNote.SourceID)
	require.Equal(t, int64(2), fromNote.SourceSeq)
	require.Equal(t, "OLD-7", fromNote.TargetRef)
	require.Equal(t, int64(1_000), fromNote.AmountPaise)
	require.Equal(t, member, fromNote.Author)

	require.Equal(t, toBill[0].ID, reversal.ReversesID)
	require.Equal(t, creditapplication.SourcePayment, reversal.SourceKind)
	require.Equal(t, int64(4), reversal.SourceSeq)
	require.Equal(t, creditapplication.TargetBill, reversal.TargetKind)
	require.Equal(t, "wrong bill", reversal.Reason)
	require.Equal(t, creditapplication.Author{OperatorPersonID: operator}, reversal.Author, "the operator person, no member")
	require.Empty(t, reversal.ReversedByID)

	byPayment := b.creditList(query.CreditApplicationFilter{SourceID: pay.String()}, query.Page{PageSize: 50}).Items
	require.Equal(t, appIDs(all[1:]), appIDs(byPayment), "the payment's entries, newest first")
	byID := map[string]query.CreditApplicationRow{}
	for _, r := range byPayment {
		byID[r.ID] = r
	}
	undone := byID[toBill[0].ID]
	require.Equal(t, reversal.ID, undone.ReversedByID)
	require.Equal(t, billID.String(), undone.TargetID)
	require.Contains(t, undone.TargetRef, "INV/", "the bill's invoice number")
	require.Equal(t, int64(3_000), undone.AmountPaise)
	require.True(t, creditDay.Equal(undone.AppliedOn), "applied on the business day: %s", undone.AppliedOn)
	require.Empty(t, undone.SourceRef)

	toOpening := b.creditList(query.CreditApplicationFilter{TargetID: owed.String()}, query.Page{PageSize: 50}).Items
	require.Equal(t, []string{fromNote.ID, all[2].ID}, appIDs(toOpening))

	// a page of one, then the next from its cursor: the keyset walks the same order
	first := b.creditList(query.CreditApplicationFilter{PartyID: b.supplier.String()}, query.Page{PageSize: 1})
	require.True(t, first.HasMore)
	cur, err := pagination.Decode(first.NextCursor, query.CreditApplicationFilter{PartyID: b.supplier.String()}.Filtered(pagination.BindTenant(pagination.ListPurchaseCreditApps, b.tid)))
	require.NoError(t, err)
	next := b.creditList(query.CreditApplicationFilter{PartyID: b.supplier.String()}, query.Page{PageSize: 2, Cursor: cur})
	require.Equal(t, appIDs(all[:1]), appIDs(first.Items))
	require.Equal(t, appIDs(all[1:3]), appIDs(next.Items))

	other, err := adapters.CreditReader{Reader: b.reader}.ListPage(ctx, tenant.ID(ids.NewV7().String()),
		query.CreditApplicationFilter{PartyID: b.supplier.String()}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.NotNil(t, other.Items)
	require.Empty(t, other.Items, "another company reads none of it")
}

// What stands to the company's credit with a supplier, one row per credit: a payment's 3,000 on account, an
// on-account payment of the old books (an opening payable at -2,000) and an issued bill-less debit note with 700 not
// yet applied. A cancelled payment, a payment wholly applied and another supplier's advance are none of it. Their sum
// is purchase.supplier_on_account_paise, which the supplier's balance reads.
func TestSupplierCredits_SumsEveryKindOfCredit(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	advance := b.paid(b.supplier, 1, 3_000, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cancelled := b.paid(b.supplier, 2, 5_000, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return payments.UpdateByID(ctx, b.tid, cancelled, func(p *payment.Payment) (bool, error) {
			return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
		})
	}))
	applied := b.paid(b.supplier, 3, 4_000, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, b.applyPayment(applied,
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: b.billOwing(1, 4_000).String(), AmountPaise: 4_000})))
	opening, err := b.onAccount(b.supplier, "PMT-9", "2026-03-05", -2_000)
	require.NoError(t, err)
	note := b.shortNote(1, time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC))
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return adapters.NewDebitNoteRepository(purchasePool(t), b.tx).UpdateByID(ctx, b.tid, note.ID(), func(d *debitnote.DebitNote) (bool, error) {
			return true, d.UseCredit(note.Amount()-700, creditNow())
		})
	}))
	b.paid(b.newSupplier(), 4, 9_000, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	got, err := query.NewGetSupplierCreditsHandler(adapters.NewSupplierRepository(purchasePool(t), b.tx), adapters.CreditReader{Reader: b.reader}).
		Handle(ctx, query.GetSupplierCreditsQuery{TenantID: b.tid, SupplierID: b.supplier})
	require.NoError(t, err)
	require.Equal(t, []query.SupplierCredit{
		{SourceKind: creditapplication.SourceOpening, SourceID: opening.String(), Number: "PMT-9", Date: time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC),
			CreatedAt: got.Credits[0].CreatedAt, AvailablePaise: 2_000},
		{SourceKind: creditapplication.SourcePayment, SourceID: advance.String(), NumberSeq: 1, Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			CreatedAt: got.Credits[1].CreatedAt, AvailablePaise: 3_000},
		{SourceKind: creditapplication.SourceDebitNote, SourceID: note.ID().String(), NumberSeq: 1, Date: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			CreatedAt: got.Credits[2].CreatedAt, AvailablePaise: 700},
	}, got.Credits)
	require.True(t, note.CreatedAt().Equal(got.Credits[2].CreatedAt), "the note's instant, dated by its business day")
	require.Equal(t, int64(5_700), got.CreditToApplyPaise)
	_, onAccount, err := adapters.SupplierReader{Reader: b.reader}.Balance(ctx, b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Equal(t, onAccount, got.CreditToApplyPaise, "the credit to apply is purchase.supplier_on_account_paise")
}

// A debit note written at 20:00 UTC on 30 November is dated 1 December, the company's business day (IST): the date
// a supplier's credits show for it is the date the apply command holds an application against. Applied the day
// before, it is refused applied_before_document; applied on the date shown, it lands.
func TestSupplierCredits_ANotesDateIsTheDateTheApplyChecks(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	note := b.shortNote(1, time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC))
	billID := b.billOwing(1, 50_000)

	got, err := query.NewGetSupplierCreditsHandler(adapters.NewSupplierRepository(purchasePool(t), b.tx), adapters.CreditReader{Reader: b.reader}).
		Handle(ctx, query.GetSupplierCreditsQuery{TenantID: b.tid, SupplierID: b.supplier})
	require.NoError(t, err)
	require.Len(t, got.Credits, 1)
	shown := got.Credits[0].Date
	require.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), shown, "the note's business day")

	apply := func(on time.Time) error {
		return b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
			PartyID: b.supplier.String(), SourceKind: creditapplication.SourceDebitNote, SourceID: note.ID().String(), AppliedOn: on, Today: creditDay,
			Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetBill, TargetID: billID.String(), AmountPaise: 1_000}}})
	}
	require.ErrorIs(t, apply(shown.AddDate(0, 0, -1)), creditapplication.ErrAppliedBeforeDocument, "the day before the date shown")
	require.NoError(t, apply(shown), "on the date shown")
}

// An opening credit applied to a bill reads its own number as the source's (an on-account payment of the old
// books, "PMT-3"), no series number, in each of the three lists.
func TestCreditApplicationLists_AnOpeningCreditNamesItsNumber(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	opening, err := b.onAccount(b.supplier, "PMT-3", "2026-03-05", -2_000)
	require.NoError(t, err)
	billID := b.billOwing(1, 8_000)
	require.NoError(t, b.applyCredit(b.tx).Handle(ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: b.supplier.String(), SourceKind: creditapplication.SourceOpening, SourceID: opening.String(), Today: creditDay,
		Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetBill, TargetID: billID.String(), AmountPaise: 1_500}}}))

	for _, f := range []query.CreditApplicationFilter{{PartyID: b.supplier.String()}, {SourceID: opening.String()}, {TargetID: billID.String()}} {
		rows := b.creditList(f, query.Page{PageSize: 50}).Items
		require.Len(t, rows, 1, "%+v", f)
		got := rows[0]
		require.Equal(t, creditapplication.SourceOpening, got.SourceKind)
		require.Equal(t, opening.String(), got.SourceID)
		require.Equal(t, "PMT-3", got.SourceRef, "the opening payable's own number")
		require.Zero(t, got.SourceSeq, "an opening payable has no series number")
		require.Contains(t, got.TargetRef, "INV/")
		require.Equal(t, int64(1_500), got.AmountPaise)
	}
}
