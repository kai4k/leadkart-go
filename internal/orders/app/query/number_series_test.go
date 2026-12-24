package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// fakeIssued records the financial year it was asked about.
type fakeIssued struct {
	issued commercepolicy.IssuedSeries
	asked  *invoicenumber.FinancialYear
}

func (f fakeIssued) IssuedInYear(_ context.Context, _ tenancy.ID, fy invoicenumber.FinancialYear) (commercepolicy.IssuedSeries, error) {
	*f.asked = fy
	return f.issued, nil
}

// The series a prefix change is judged against is the financial year of the company's business day.
func TestNumberSeries_ReadsTheFinancialYearOfTheBusinessDay(t *testing.T) {
	t.Parallel()
	var asked invoicenumber.FinancialYear
	want := commercepolicy.IssuedSeries{InvoiceLastSerial: 7, InvoicePrefixes: []string{"INV"}}
	// 31 March 2027, 19:00 UTC is already 1 April in India: financial year 2027-28.
	at := func() time.Time { return time.Date(2027, 3, 31, 19, 0, 0, 0, time.UTC) }
	h := query.NewNumberSeriesHandler(fakeIssued{issued: want, asked: &asked}, initialPolicy{}, at)

	got, err := h.Handle(t.Context(), query.NumberSeriesQuery{TenantID: "t-1"})
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, invoicenumber.FinancialYear("2027-28"), asked)

	_, err = h.Handle(t.Context(), query.NumberSeriesQuery{})
	require.Error(t, err)

	boom := errors.New("replica down")
	_, err = query.NewNumberSeriesHandler(fakeIssued{asked: &asked}, failingPolicy{err: boom}, at).Handle(t.Context(), query.NumberSeriesQuery{TenantID: "t-1"})
	require.ErrorIs(t, err, boom)
}

type failingPolicy struct{ err error }

func (f failingPolicy) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Versioned{}, f.err
}
