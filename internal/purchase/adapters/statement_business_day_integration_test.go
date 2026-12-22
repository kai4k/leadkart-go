//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — a debit note's date on the supplier statement is the one business-day rule
// (company.BusinessDay), its offset passed in by Go, on real Postgres under RLS.
// arch-test:raw-sql-reason — the offset test runs the SHIPPED SupplierStatement text (pgtest.ShippedStatement) at
// an offset of its own, which the repository never sends, to prove the statement reads no zone of its own.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// noteDay is the business day the statement tests date their notes around.
var noteDay = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

// issuedNoteAt issues, at once, a bill-less short-supply debit note of b's supplier made at the instant at.
func (b openingBooks) issuedNoteAt(seq int64, at time.Time) *debitnote.DebitNote {
	b.t.Helper()
	d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: b.supplier.String(), Reason: debitnote.ReasonShort, Now: at,
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 1, RatePaise: 1_000, GSTRateBps: 0}}})
	require.NoError(b.t, err)
	require.NoError(b.t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return adapters.NewDebitNoteRepository(purchasePool(b.t), b.tx).Add(ctx, d)
	}))
	return d
}

// A note made the last instant before a business day begins and one made as it begins land on the statement on the
// dates Go gives them (company.BusinessDay): two different days, the same in SQL and in Go.
func TestSupplierStatement_DatesANoteOnTheBusinessDayGoGivesIt(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	start := expiry.DayStart(noteDay, company.BusinessDayOffsetMinutes())
	before, at := b.issuedNoteAt(1, start.Add(-time.Microsecond)), b.issuedNoteAt(2, start)

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	dates := map[string]string{}
	for _, r := range ledger.Items {
		dates[r.DocID] = r.DocDate.Format(time.DateOnly)
	}

	for _, n := range []*debitnote.DebitNote{before, at} {
		require.Equal(t, company.BusinessDay(n.CreatedAt()).Format(time.DateOnly), dates[n.ID().String()], "note made at %s", n.CreatedAt())
	}
	require.Equal(t, noteDay.AddDate(0, 0, -1).Format(time.DateOnly), dates[before.ID().String()], "made before the day begins")
	require.Equal(t, noteDay.Format(time.DateOnly), dates[at.ID().String()], "made as the day begins")
}

// The statement dates a note at the offset Go passes it and at no zone of its own: the note made as the company's
// business day begins is of the day before at offset 0 (UTC) and of that day at the company's offset.
func TestSupplierStatement_DatesANoteAtTheOffsetItIsPassed(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	offset := company.BusinessDayOffsetMinutes()
	require.NotZero(t, offset, "the test needs a company offset other than UTC's")
	b.issuedNoteAt(1, expiry.DayStart(noteDay, offset))
	st := pgtest.ShippedStatement(t, "sql/bills.sql", "SupplierStatement")

	dateAt := func(minutes int) string {
		args := st.Args(t, nil, map[string]any{"tenant_id": b.tid.String(), "supplier_id": b.supplier.String(),
			"cursor_created_at": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_id": "ffffffff-ffff-ffff-ffff-ffffffffffff",
			"row_limit": 10, "business_day_offset_minutes": minutes})
		var got time.Time
		require.NoError(t, b.tx.WithinTenantTx(t.Context(), b.tid.String(), func(ctx context.Context) error {
			tx, ok := pg.TxFromContext(ctx)
			if !ok {
				return errors.New("no transaction on the context")
			}
			return tx.QueryRow(ctx, "SELECT doc_date FROM ("+st.SQL+") AS s WHERE kind = 'debit_note'", args...).Scan(&got)
		}))
		return got.Format(time.DateOnly)
	}

	require.Equal(t, noteDay.AddDate(0, 0, -1).Format(time.DateOnly), dateAt(0), "at offset 0 the note is of the UTC day")
	require.Equal(t, noteDay.Format(time.DateOnly), dateAt(offset), "at the company's offset the note is of its business day")
}
