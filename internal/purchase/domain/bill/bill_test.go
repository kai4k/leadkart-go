package bill_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func line(rate, refRate int64) bill.LineInput {
	return bill.LineInput{GRNID: ids.NewV7().String(), GRNLineNo: 1, Kind: "product", ItemID: ids.NewV7().String(),
		Qty: 100, RatePaise: rate, ReferenceRatePaise: refRate, GSTRateBps: 500}
}

func input(terms bill.Terms, total int64, lines ...bill.LineInput) bill.NewInput {
	return bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: memberid.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), InvoiceNo: "INV/0042",
		BillDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), ITCEligible: true, InvoiceTotalPaise: total,
		Terms: terms, Lines: lines, Now: now}
}

var (
	inState      = bill.Terms{SupplierState: "29", CompanyState: "29", SupplierRegistered: true, TaxOf: taxOf("29", "29"), PaymentTermsDays: 30, RateToleranceBps: 200, InvoiceTotalTolerancePaise: 100}
	otherState   = bill.Terms{SupplierState: "06", CompanyState: "29", SupplierRegistered: true, TaxOf: taxOf("06", "29"), PaymentTermsDays: 30, RateToleranceBps: 200, InvoiceTotalTolerancePaise: 100}
	unregistered = bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, RateToleranceBps: 200, InvoiceTotalTolerancePaise: 100}
)

// taxOf is the rule the app layer injects: common/gsttax for the two states.
func taxOf(supplierState, companyState string) func(int64, int) (bill.Tax, error) {
	return func(taxable int64, rateBps int) (bill.Tax, error) {
		s, err := gsttax.Compute(supplierState, companyState, taxable, rateBps)
		return bill.Tax{CGST: s.CGST, SGST: s.SGST, IGST: s.IGST}, err
	}
}

func TestNew_IntraStateSplitsCGSTAndSGST(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.EqualValues(t, 500000, b.Taxable())
	require.Equal(t, bill.Tax{CGST: 12500, SGST: 12500}, b.Tax())
	require.EqualValues(t, 525000, b.Total())
	require.EqualValues(t, 525000, b.Outstanding())
	require.Zero(t, b.RoundOff())
	require.True(t, b.ITCEligible())
	require.Equal(t, bill.ReviewOK, b.Review())
	require.Equal(t, "2026-27", b.FiscalYear())
}

func TestNew_InterStateIsIGST(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(otherState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.Tax{IGST: 25000}, b.Tax())
}

// GST 2.0 is the only rule: a line at a retired slab (12%, 28%) is refused, whatever its supplier.
func TestNew_ARetiredSlabIsRefused(t *testing.T) {
	t.Parallel()
	for _, rate := range []int{1200, 2800} {
		l := line(5000, 5000)
		l.GSTRateBps = rate
		_, err := bill.New(input(inState, int64(500000+500000*rate/10000), l))
		require.ErrorIs(t, err, bill.ErrInvalid, "rate %d", rate)
	}
}

// PUR-I1: a supplier without a GSTIN charges no GST, so the bill carries no tax heads and no input
// credit, whatever the product's rate.
func TestNew_UnregisteredSupplierCarriesNoTax(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(unregistered, 500000, line(5000, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.Tax{}, b.Tax())
	require.False(t, b.ITCEligible(), "no input credit on a bill that charged no GST")
	require.EqualValues(t, 500000, b.Total())
	require.EqualValues(t, 500000, b.Outstanding())
	_, err = bill.New(input(unregistered, 525000, line(5000, 5000)))
	require.ErrorIs(t, err, bill.ErrTotalMismatch, "an invoice total with GST added is not this bill")
}

// PUR-I2: the supplier's invoice total is entered; within a rupee it becomes the round-off line and the
// bill owes exactly that total; beyond a rupee the bill is refused with both numbers.
func TestNew_InvoiceTotalAndRoundOff(t *testing.T) {
	t.Parallel()
	// 3 x 7.46 = 22.38 + 5% intra (0.56 + 0.56, 55.95 paise a head) = 23.50; the invoice prints 23.00
	l := bill.LineInput{GRNID: ids.NewV7().String(), GRNLineNo: 1, Kind: "product", ItemID: ids.NewV7().String(),
		Qty: 3, RatePaise: 746, ReferenceRatePaise: 746, GSTRateBps: 500}
	b, err := bill.New(input(inState, 2300, l))
	require.NoError(t, err)
	require.Equal(t, bill.Tax{CGST: 56, SGST: 56}, b.Tax())
	require.EqualValues(t, -50, b.RoundOff())
	require.EqualValues(t, 2300, b.Total())
	require.EqualValues(t, 2300, b.Outstanding(), "the payable is the supplier's figure")

	for name, tc := range map[string]struct {
		total int64
		ok    bool
	}{
		"a rupee up":           {2450, true},
		"a rupee down":         {2250, true},
		"a rupee and a paisa":  {2451, false},
		"the tax left out":     {2238, false},
		"a negative total":     {-1, false},
		"exactly the computed": {2350, true},
	} {
		_, err := bill.New(input(inState, tc.total, l))
		if tc.ok {
			require.NoError(t, err, name)
			continue
		}
		require.Error(t, err, name)
	}
	_, err = bill.New(input(inState, 2700, l))
	var mm *bill.TotalMismatchError
	require.ErrorAs(t, err, &mm)
	require.EqualValues(t, 2700, mm.InvoiceTotalPaise)
	require.EqualValues(t, 2350, mm.ComputedTotalPaise)
	require.EqualValues(t, 100, mm.TolerancePaise)

	// PUR-M4: the tolerance is the company's: ₹2 lets 2500 through, 0 asks for the exact figure
	wide := inState
	wide.InvoiceTotalTolerancePaise = 200
	b, err = bill.New(input(wide, 2500, l))
	require.NoError(t, err)
	require.EqualValues(t, 150, b.RoundOff())
	exact := inState
	exact.InvoiceTotalTolerancePaise = 0
	_, err = bill.New(input(exact, 2300, l))
	require.ErrorIs(t, err, bill.ErrTotalMismatch)
	_, err = bill.New(input(exact, 2350, l))
	require.NoError(t, err)
	tooWide := inState
	tooWide.InvoiceTotalTolerancePaise = bill.MaxRoundOffPaise + 1
	_, err = bill.New(input(tooWide, 2350, l))
	require.ErrorIs(t, err, bill.ErrInvalid)
}

func TestNew_RateVarianceHoldsTheBill(t *testing.T) {
	t.Parallel()
	// 2% tolerance: 5090 against 5000 is 1.8%, 5200 is 4%
	ok, err := bill.New(input(inState, 534450, line(5090, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewOK, ok.Review())
	in := input(inState, 546000, line(5200, 5000))
	held, err := bill.New(in)
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, held.Review())

	require.ErrorIs(t, held.ApplyPayment(1000, now), bill.ErrNeedsReview, "a held bill takes no payment")
	require.ErrorIs(t, held.AcceptVariance(in.Actor, now), bill.ErrOwnBill, "maker-checker: who entered it cannot release it")
	require.Equal(t, bill.ReviewNeedsReview, held.Review())
	checker := memberid.ID(ids.NewV7().String())
	require.NoError(t, held.AcceptVariance(checker, now))
	require.Equal(t, checker, held.VarianceAcceptedBy())
	require.NoError(t, held.ApplyPayment(1000, now))
	require.ErrorIs(t, held.AcceptVariance(checker, now), bill.ErrNothingToAccept)
}

// PUR-I4: a bill against a receipt without an order is compared with the receipt's rate; a lower rate
// than agreed holds the bill too (a variance either way).
func TestNew_ReferenceRateEitherWay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rate, ref int64
		held      bool
	}{
		"receipt rate, billed 4% above": {5200, 5000, true},
		"receipt rate, billed 4% below": {4800, 5000, true},
		"received free, billed at rate": {5000, 0, true},
		"received free, billed free":    {0, 0, false},
	} {
		l := line(tc.rate, tc.ref)
		total := l.Qty*tc.rate + 2*((l.Qty*tc.rate*500*2+20000)/40000)
		b, err := bill.New(input(inState, total, l))
		require.NoError(t, err, name)
		require.Equal(t, tc.held, b.Review() == bill.ReviewNeedsReview, name)
	}
}

func TestDueDate_MSMECap(t *testing.T) {
	t.Parallel()
	d := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	require.Equal(t, d.AddDate(0, 0, 90), bill.DueOn(d, 90, false))
	require.Equal(t, d.AddDate(0, 0, 45), bill.DueOn(d, 90, true), "a micro or small supplier is paid within 45 days")
	require.Equal(t, d.AddDate(0, 0, 30), bill.DueOn(d, 30, true))
	require.Equal(t, 45, bill.TermsDays(90, true), "the terms a bill is due on, capped alike")
	require.Equal(t, 90, bill.TermsDays(90, false))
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
	b, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.NoError(t, b.ApplyPayment(100000, now))
	require.NoError(t, b.ApplyDebit(25000, now))
	require.EqualValues(t, 400000, b.Outstanding())
	require.EqualValues(t, 100000, b.Paid())
	require.EqualValues(t, 25000, b.Debited())
	require.Equal(t, b.Total(), b.Paid()+b.Debited()+b.Outstanding())
	require.ErrorIs(t, b.ApplyPayment(400001, now), bill.ErrExceedsOutstanding)
	require.ErrorIs(t, b.ApplyPayment(0, now), bill.ErrInvalid)
	require.EqualValues(t, 400000, b.Outstanding(), "a refused payment changes nothing")
	require.NoError(t, b.ApplyPayment(400000, now))
	require.Zero(t, b.Outstanding())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	in := input(inState, 525000, line(5000, 5000))
	in.InvoiceNo = "///"
	_, err := bill.New(in)
	require.ErrorIs(t, err, bill.ErrInvalid, "an invoice number with no letter or digit has no key")
	_, err = bill.New(input(inState, 0))
	require.ErrorIs(t, err, bill.ErrInvalid, "a bill without lines")
	_, err = bill.New(input(bill.Terms{CompanyState: "29", SupplierRegistered: true, TaxOf: taxOf("", "29")}, 560000, line(5000, 5000)))
	require.ErrorIs(t, err, bill.ErrInvalid, "the supplier's state is required for the tax")
	_, err = bill.New(input(bill.Terms{SupplierState: "29", CompanyState: "29", SupplierRegistered: true}, 560000, line(5000, 5000)))
	require.ErrorIs(t, err, bill.ErrInvalid, "a registered supplier's bill without its tax rule is refused")
	big := line(100_000_001, 100_000_001)
	_, err = bill.New(input(inState, 0, big))
	require.ErrorIs(t, err, bill.ErrInvalid, "a rate over the bound")
	_, err = bill.New(input(inState, 0, line(0, 0)))
	require.ErrorContains(t, err, "rate_paise", "a billed line without a rate")
}

// A debit note that fails puts its amount back on what is owed (design X4E §4): the compensation of the lock
// the note took when it was issued.
func TestBill_ReverseDebitRestoresTheOutstanding(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.NoError(t, b.ApplyDebit(25000, now))
	require.NoError(t, b.ApplyDebit(10000, now))
	require.NoError(t, b.ApplyPayment(100000, now), "a payment between the lock and the failure")
	b.PullEvents()
	note := ids.NewV7().String()

	require.NoError(t, b.ReverseDebit(note, 25000, now))
	require.EqualValues(t, 10000, b.Debited())
	require.EqualValues(t, 525000-100000-10000, b.Outstanding())
	require.Equal(t, b.Total(), b.Paid()+b.Debited()+b.Outstanding())
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	dr, ok := evs[0].(bill.DebitReversed)
	require.True(t, ok)
	require.Equal(t, note, dr.NoteID)
	require.EqualValues(t, 25000, dr.AmountPaise)

	require.ErrorIs(t, b.ReverseDebit(note, 10001, now), bill.ErrInvalid, "more than the bill was ever debited")
	require.ErrorIs(t, b.ReverseDebit(note, 0, now), bill.ErrInvalid)
	require.EqualValues(t, 10000, b.Debited(), "a refused reversal changes nothing")
}

// Review focus 2: undoing an application whose bill was since settled by another payment puts the amount
// back on the bill (outstanding rises) and never refuses; only more than was ever paid is refused.
func TestBill_ReversePaymentRaisesOutstandingWhateverWasPaidSince(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(unregistered, 10000, line(100, 100)))
	require.NoError(t, err)
	require.EqualValues(t, 10000, b.Total())
	require.NoError(t, b.ApplyPayment(4000, now), "application A")
	require.NoError(t, b.ApplyPayment(6000, now), "payment B settles the rest")
	require.Zero(t, b.Outstanding())
	b.PullEvents()
	v := b.Version()

	later := now.Add(time.Hour)
	require.NoError(t, b.ReversePayment(4000, later))
	require.EqualValues(t, 4000, b.Outstanding())
	require.EqualValues(t, 6000, b.Paid())
	require.Equal(t, b.Total(), b.Paid()+b.Debited()+b.Outstanding())
	require.Equal(t, v+1, b.Version())
	require.Equal(t, later, b.UpdatedAt())
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, bill.PaymentReversed{BillID: b.ID(), TenantID: b.TenantID(), SupplierID: b.SupplierID(), AmountPaise: 4000, At: later}, evs[0])

	require.ErrorIs(t, b.ReversePayment(7000, later), bill.ErrInvalid, "more than was ever paid")
	require.ErrorIs(t, b.ReversePayment(0, later), bill.ErrInvalid)
	require.EqualValues(t, 6000, b.Paid(), "a refused reversal changes nothing")
	require.Empty(t, b.PullEvents())
}

// A bill's Balance is what a settlement reads of it, and its CheckTake the refusal of a payment's or a debit's take,
// decided without a move.
func TestBalance_IsWhatASettlementReadsAndChecksTheTake(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	version := b.Version()
	bal := b.Balance()
	require.Equal(t, bill.Balance{ID: b.ID(), Review: b.Review(), BillDate: b.BillDate(), Outstanding: b.Outstanding()}, bal)
	require.NoError(t, bal.CheckTake(b.Outstanding()))
	require.ErrorIs(t, bal.CheckTake(b.Outstanding()+1), bill.ErrExceedsOutstanding)
	require.ErrorIs(t, bal.CheckTake(0), bill.ErrInvalid)
	require.EqualValues(t, 525000, b.Outstanding())
	require.Equal(t, version, b.Version(), "a check moves nothing")
}

func TestRevise_AHeldBillIsEnteredAgain(t *testing.T) {
	t.Parallel()
	l := line(5200, 5000)
	in := input(inState, 546000, l)
	held, err := bill.New(in)
	require.NoError(t, err)
	held.PullEvents()

	reviser := memberid.ID(ids.NewV7().String())
	l.RatePaise = 5300
	again := input(inState, 556500, l)
	again.Actor, again.InvoiceNo, again.Now = reviser, "INV/0043", now.Add(time.Hour)
	require.NoError(t, held.Revise(again))
	require.Equal(t, in.ID, held.ID())
	require.Equal(t, in.NumberSeq, held.NumberSeq())
	require.Equal(t, in.Actor, held.CreatedBy())
	require.Equal(t, []memberid.ID{reviser}, held.RevisedBy())
	require.Equal(t, "INV/0043", held.InvoiceNo())
	require.EqualValues(t, 556500, held.Outstanding())
	require.Equal(t, bill.ReviewNeedsReview, held.Review())
	require.EqualValues(t, 1, held.Version())
	events := held.PullEvents()
	require.Len(t, events, 1)
	require.IsType(t, bill.Revised{}, events[0])

	require.ErrorIs(t, held.AcceptVariance(reviser, now), bill.ErrOwnBill, "who revised it cannot release it")
	require.ErrorIs(t, held.AcceptVariance(in.Actor, now), bill.ErrOwnBill)

	// a second editor takes nothing from the first: neither can release it
	second := memberid.ID(ids.NewV7().String())
	again.Actor = second
	require.NoError(t, held.Revise(again))
	require.Equal(t, []memberid.ID{reviser, second}, held.RevisedBy())
	require.ErrorIs(t, held.AcceptVariance(reviser, now), bill.ErrOwnBill)
	require.ErrorIs(t, held.AcceptVariance(second, now), bill.ErrOwnBill)
	require.NoError(t, held.Revise(again))
	require.Len(t, held.RevisedBy(), 2, "an editor is named once")

	l.RatePaise = 5000
	right := input(inState, 525000, l)
	right.Actor = reviser
	require.NoError(t, held.Revise(right))
	require.Equal(t, bill.ReviewOK, held.Review())
	require.ErrorIs(t, held.Revise(right), bill.ErrNotHeld)
}

func TestRevise_Refusals(t *testing.T) {
	t.Parallel()
	l := line(5200, 5000)
	held, err := bill.New(input(inState, 546000, l))
	require.NoError(t, err)

	more := l
	more.Qty = 101
	require.ErrorIs(t, held.Revise(input(inState, 551460, more)), bill.ErrInvalid, "the quantity stays")
	require.ErrorIs(t, held.Revise(input(inState, 546000, line(5200, 5000))), bill.ErrInvalid, "the receipt lines stay")
	require.ErrorIs(t, held.Revise(input(inState, 999, l)), bill.ErrTotalMismatch)
	require.EqualValues(t, 0, held.Version(), "a refused revision changes nothing")

	require.NoError(t, held.Cancel("wrong supplier", memberid.ID(ids.NewV7().String()), now))
	require.ErrorIs(t, held.Revise(input(inState, 546000, l)), bill.ErrCancelled)
}
