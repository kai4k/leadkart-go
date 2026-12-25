//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared test database.
// arch-test:sql-contract — the MSME outstanding report ties to the supplier balance, on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func (b openingBooks) msmeSupplier(category supplier.MSMECategory) supplier.ID {
	b.t.Helper()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: b.tid, Actor: b.actor,
		Details: supplier.Details{Name: "MSME " + ids.NewV7().String()[24:], Kind: supplier.KindPacking, StateCode: "29", MSMECategory: category},
		Now:     time.Now().UTC()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewSupplierRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), s))
	return s.ID()
}

// The report's total is the micro and small suppliers' outstanding in their balances (bills and opening
// payables, advances excluded), and each row falls due 15 days after its date without a term, else at the
// term capped at 45 days.
func TestMSMEOutstanding_TiesToSupplierBalances(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	b.supplier = b.msmeSupplier(supplier.MSMEMicro)
	small, medium := b.msmeSupplier(supplier.MSMESmall), b.msmeSupplier(supplier.MSMEMedium)
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	post := func(sup supplier.ID, number string, billed, due time.Time, open int64) {
		t.Helper()
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid,
			SupplierID: sup.String(), Kind: openingpayable.KindBill, Number: number, BillDate: billed, DueOn: due,
			TermsDays: int(due.Sub(billed).Hours() / 24), OpenPaise: open, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC()})
		require.NoError(t, err)
		require.NoError(t, b.openings.AddMany(t.Context(), b.tid, []*openingpayable.OpeningPayable{o}))
	}
	post(small, "NO-TERM", day(time.May, 1), day(time.May, 1), 1_000)
	post(small, "LONG-TERM", day(time.May, 1), day(time.August, 1), 2_000)
	post(medium, "MEDIUM", day(time.May, 1), day(time.May, 31), 4_000)
	b.billOwing(1, 8_000) // dated 2026-11-20 on 30 days, the micro supplier's

	rows, err := query.NewMSMEOutstandingHandler(b.reader).Handle(t.Context(),
		query.MSMEOutstandingQuery{TenantID: b.tid, Period: reportperiod.Period{From: day(time.April, 1), To: day(time.December, 25)}, Now: day(time.December, 25), Limit: 50})
	require.NoError(t, err)

	due := map[string]time.Time{}
	var total int64
	for _, r := range rows {
		due[r.Number] = r.MSMEDue
		total += r.OutstandingPaise
		require.Equal(t, r.OutstandingPaise, r.AtRiskPaise)
	}
	require.Len(t, rows, 3, "the medium supplier has no 45-day limit")
	require.Equal(t, day(time.May, 16), due["NO-TERM"].UTC())
	require.Equal(t, day(time.June, 15), due["LONG-TERM"].UTC())

	var owed int64
	for _, sup := range []supplier.ID{b.supplier, small} {
		outstanding, _, err := adapters.SupplierReader{Reader: b.reader}.Balance(t.Context(), b.tid, sup.String())
		require.NoError(t, err)
		owed += outstanding
	}
	require.Equal(t, owed, total)
}
