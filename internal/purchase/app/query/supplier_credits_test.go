package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

// creditRows answers a supplier's credits in the order given, whoever is asked.
type creditRows []query.SupplierCredit

func (c creditRows) SupplierCredits(context.Context, tenant.ID, string) ([]query.SupplierCredit, error) {
	return append([]query.SupplierCredit(nil), c...), nil
}

// A supplier's credits come oldest date first, a debit note dated by its business day (IST: written 20:00 UTC on
// 30 November, it is a note of 1 December, after the payment of 30 November although its id sorts first), and the
// credit to apply is their sum. Another company's supplier is not found.
func TestGetSupplierCredits_OldestDateFirstAndSummed(t *testing.T) {
	t.Parallel()
	repo, tid := suppliertest.NewFakeRepository(), tenant.ID(ids.NewV7().String())
	s := aSupplier(t, repo, tid)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	note := query.SupplierCredit{SourceKind: creditapplication.SourceDebitNote, SourceID: "0193a1b2-0000-7000-8000-000000000001",
		NumberSeq: 3, CreatedAt: time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC), AvailablePaise: 700}
	paid := query.SupplierCredit{SourceKind: creditapplication.SourcePayment, SourceID: "0193a1b2-0000-7000-8000-000000000002",
		NumberSeq: 9, Date: day(2026, 11, 30), CreatedAt: time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC), AvailablePaise: 3_000}
	opening := query.SupplierCredit{SourceKind: creditapplication.SourceOpening, SourceID: "0193a1b2-0000-7000-8000-000000000003",
		Number: "ADV-1", Date: day(2026, 4, 1), CreatedAt: time.Date(2026, 6, 1, 5, 0, 0, 0, time.UTC), AvailablePaise: 2_000}
	h := query.NewGetSupplierCreditsHandler(repo, creditRows{note, paid, opening})

	got, err := h.Handle(t.Context(), query.GetSupplierCreditsQuery{TenantID: tid, SupplierID: s.ID()})
	require.NoError(t, err)
	require.Equal(t, int64(5_700), got.CreditToApplyPaise)
	var order []string
	for _, c := range got.Credits {
		order = append(order, c.SourceID)
	}
	require.Equal(t, []string{opening.SourceID, paid.SourceID, note.SourceID}, order)
	require.Equal(t, day(2026, 12, 1), got.Credits[2].Date, "a debit note's date is its business day")

	_, err = h.Handle(t.Context(), query.GetSupplierCreditsQuery{TenantID: tenant.ID(ids.NewV7().String()), SupplierID: s.ID()})
	require.ErrorIs(t, err, supplier.ErrNotFound)
}

// A supplier with nothing to its credit has an empty list, never null, and nothing to apply.
func TestGetSupplierCredits_NoneIsEmpty(t *testing.T) {
	t.Parallel()
	repo, tid := suppliertest.NewFakeRepository(), tenant.ID(ids.NewV7().String())
	s := aSupplier(t, repo, tid)
	got, err := query.NewGetSupplierCreditsHandler(repo, creditRows{}).Handle(t.Context(), query.GetSupplierCreditsQuery{TenantID: tid, SupplierID: s.ID()})
	require.NoError(t, err)
	require.NotNil(t, got.Credits)
	require.Empty(t, got.Credits)
	require.Zero(t, got.CreditToApplyPaise)
}
