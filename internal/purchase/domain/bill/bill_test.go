package bill_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func line(rate, poRate int64) bill.LineInput {
	return bill.LineInput{GRNID: ids.NewV7().String(), GRNLineNo: 1, Kind: "product", ItemID: ids.NewV7().String(),
		Qty: 100, RatePaise: rate, PORatePaise: poRate, GSTRateBps: 1200}
}

func input(terms bill.Terms, lines ...bill.LineInput) bill.NewInput {
	return bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: membership.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), InvoiceNo: "INV/0042",
		BillDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), ITCEligible: true, Terms: terms, Lines: lines, Now: now}
}

// splitFor is the tax rule the app layer injects: common/gsttax for the two states.
func splitFor(supplierState, companyState string) func(int64, int) (bill.Tax, error) {
	return func(taxable int64, rateBps int) (bill.Tax, error) {
		s, err := gsttax.Compute(supplierState, companyState, taxable, rateBps)
		return bill.Tax{CGST: s.CGST, SGST: s.SGST, IGST: s.IGST}, err
	}
}

var (
	inState    = bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, RateToleranceBps: 200, Split: splitFor("29", "29")}
	otherState = bill.Terms{SupplierState: "06", CompanyState: "29", PaymentTermsDays: 30, RateToleranceBps: 200, Split: splitFor("06", "29")}
)

func TestNew_IntraStateSplitsCGSTAndSGST(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(inState, line(5000, 5000)))
	require.NoError(t, err)
	require.EqualValues(t, 500000, b.Taxable())
	require.EqualValues(t, 30000, b.Tax().CGST)
	require.EqualValues(t, 30000, b.Tax().SGST)
	require.Zero(t, b.Tax().IGST)
	require.EqualValues(t, 560000, b.Total())
	require.EqualValues(t, 560000, b.Outstanding())
	require.Equal(t, bill.ReviewOK, b.Review())
	require.Equal(t, "2026-27", b.FiscalYear())
}

func TestNew_InterStateIsIGST(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(otherState, line(5000, 0)))
	require.NoError(t, err)
	require.EqualValues(t, 60000, b.Tax().IGST)
	require.Zero(t, b.Tax().CGST)
}

func TestNew_RateVarianceHoldsTheBill(t *testing.T) {
	t.Parallel()
	// 2% tolerance: 5090 against 5000 is 1.8%, 5200 is 4%
	ok, err := bill.New(input(inState, line(5090, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewOK, ok.Review())
	held, err := bill.New(input(inState, line(5200, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, held.Review())

	require.ErrorIs(t, held.ApplyPayment(1000, now), bill.ErrNeedsReview, "a held bill takes no payment")
	require.NoError(t, held.AcceptVariance(now))
	require.NoError(t, held.ApplyPayment(1000, now))
	require.ErrorIs(t, held.AcceptVariance(now), bill.ErrNothingToAccept)
}

func TestDueDate_MSMECap(t *testing.T) {
	t.Parallel()
	d := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	require.Equal(t, d.AddDate(0, 0, 90), bill.DueOn(d, 90, false))
	require.Equal(t, d.AddDate(0, 0, 45), bill.DueOn(d, 90, true), "a micro or small supplier is paid within 45 days")
	require.Equal(t, d.AddDate(0, 0, 30), bill.DueOn(d, 30, true))
}

func TestInvoiceKeyAndFiscalYear(t *testing.T) {
	t.Parallel()
	require.Equal(t, "INV0042", bill.InvoiceKey("inv/0042"))
	require.Equal(t, bill.InvoiceKey("INV-0042"), bill.InvoiceKey(" inv 0042 "))
	require.Equal(t, "2025-26", bill.FiscalYear(time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)))
	require.Equal(t, "2026-27", bill.FiscalYear(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)))
}

func TestPaymentAndDebitLowerOutstanding(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(inState, line(5000, 5000)))
	require.NoError(t, err)
	require.NoError(t, b.ApplyPayment(100000, now))
	require.NoError(t, b.ApplyDebit(60000, now))
	require.EqualValues(t, 400000, b.Outstanding())
	require.EqualValues(t, 100000, b.Paid())
	require.EqualValues(t, 60000, b.Debited())
	require.EqualValues(t, b.Total(), b.Paid()+b.Debited()+b.Outstanding())
	require.ErrorIs(t, b.ApplyPayment(400001, now), bill.ErrExceedsOutstanding)
	require.ErrorIs(t, b.ApplyPayment(0, now), bill.ErrInvalid)
	require.EqualValues(t, 400000, b.Outstanding(), "a refused payment changes nothing")
	require.NoError(t, b.ApplyPayment(400000, now))
	require.Zero(t, b.Outstanding())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	in := input(inState, line(5000, 0))
	in.InvoiceNo = "///"
	_, err := bill.New(in)
	require.ErrorIs(t, err, bill.ErrInvalid, "an invoice number with no letter or digit has no key")
	_, err = bill.New(input(inState))
	require.ErrorIs(t, err, bill.ErrInvalid, "a bill without lines")
	_, err = bill.New(input(bill.Terms{CompanyState: "29", Split: splitFor("", "29")}, line(5000, 0)))
	require.ErrorIs(t, err, bill.ErrInvalid, "the supplier's state is required for the tax split")
	_, err = bill.New(input(bill.Terms{SupplierState: "29", CompanyState: "29"}, line(5000, 0)))
	require.ErrorIs(t, err, bill.ErrInvalid, "a bill without its tax rule is refused")
}
