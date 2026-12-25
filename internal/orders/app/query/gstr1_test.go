package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type gstr1Fake struct {
	issued []string
	own    string
	source query.Gstr1Source
}

func (f gstr1Fake) GSTSellerGSTINs(context.Context, tenancy.ID, time.Time, time.Time) ([]string, error) {
	return f.issued, nil
}

func (f gstr1Fake) Gstr1Source(context.Context, tenancy.ID, time.Time, time.Time, int) (query.Gstr1Source, error) {
	return f.source, nil
}

func (f gstr1Fake) CompanyGSTIN(context.Context, tenancy.ID) (string, error) { return f.own, nil }

func gstr1Of(t *testing.T, f gstr1Fake, from, to string) (query.Gstr1View, error) {
	t.Helper()
	day := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		require.NoError(t, err)
		return d
	}
	return query.NewGstr1Handler(f, f).Handle(t.Context(), query.Gstr1Query{
		Period: query.ReportPeriod{Period: reportperiod.Period{From: day(from), To: day(to)}, OffsetMinutes: 330},
	})
}

func TestGstr1_RefusesAMonthAndAHalf(t *testing.T) {
	t.Parallel()
	_, err := gstr1Of(t, gstr1Fake{own: "29ABCPE1234F1Z5"}, "2026-10-01", "2026-11-15")
	var refused *reportperiod.Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, reportperiod.CodeInvalidReturnPeriod, refused.Code)
}

func TestGstr1_RefusesAPeriodUnderTwoGSTINs(t *testing.T) {
	t.Parallel()
	_, err := gstr1Of(t, gstr1Fake{issued: []string{"27ABCPE1234F1Z5", "29ABCPE1234F1Z5"}}, "2026-10-01", "2026-10-31")
	var mismatch *query.GSTINMismatchError
	require.ErrorAs(t, err, &mismatch)
	require.Equal(t, []string{"27ABCPE1234F1Z5", "29ABCPE1234F1Z5"}, mismatch.GSTINs)
}

func TestGstr1_TheReturnCarriesTheInvoicesGSTIN(t *testing.T) {
	t.Parallel()
	// issued at 20:00 UTC, which is the next business day in India
	issued := time.Date(2026, 10, 4, 20, 0, 0, 0, time.UTC)
	view, err := gstr1Of(t, gstr1Fake{
		issued: []string{"29ABCPE1234F1Z5"}, own: "27ABCPE1234F1Z5",
		source: query.Gstr1Source{Invoices: []query.GSTInvoiceLine{{
			InvoiceID: "i1", Day: issued, BuyerGSTIN: "29AAAAA0000A1Z5", PlaceOfSupply: "29", CompanyState: "29", RateBps: 1200, TaxablePaise: 100,
		}}},
	}, "2026-10-01", "2026-10-31")
	require.NoError(t, err)
	require.Equal(t, "29ABCPE1234F1Z5", view.GSTIN)
	require.Equal(t, "102026", view.FP)
	require.Equal(t, 5, view.Return.B2B[0].Day.Day())

	view, err = gstr1Of(t, gstr1Fake{own: "27ABCPE1234F1Z5"}, "2026-10-01", "2026-12-31")
	require.NoError(t, err)
	require.Equal(t, "27ABCPE1234F1Z5", view.GSTIN, "a period with no invoice takes the company's GSTIN")
}

func TestGstr1_RefusesAnUnregisteredCompany(t *testing.T) {
	t.Parallel()
	_, err := gstr1Of(t, gstr1Fake{}, "2026-10-01", "2026-10-31")
	require.ErrorIs(t, err, query.ErrCompanyNotGSTRegistered)
}
