//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared test database,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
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
			Start: creditNow().AddDate(0, -1, 0), End: creditNow().AddDate(0, 1, 0), ITC: itc}, query.PurchaseRegisterAfter{}, 10)
		require.NoError(t, err)
		return rows
	}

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
