package bill_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

func discounted(qty, rate int64, trade int, scheme int64, cash int) bill.LineInput {
	l := line(rate, rate)
	l.Qty = qty
	l.TradeDiscountBps, l.SchemeDiscountPaise, l.CashDiscountBps = trade, scheme, cash
	return l
}

func slab(bps int) *int { return &bps }

func TestLineTaxable_DiscountOrder(t *testing.T) {
	t.Parallel()
	b, err := bill.New(input(unregistered, 8330, discounted(10, 1000, 1000, 500, 200)))
	require.NoError(t, err)
	got := b.Lines()[0]
	require.EqualValues(t, 10000, got.GrossPaise)
	require.EqualValues(t, 8330, got.TaxablePaise, "trade on gross, then scheme, then cash on the rest")
	require.EqualValues(t, 1670, got.DiscountPaise)
	require.EqualValues(t, 833, got.NetRatePaise())
	require.EqualValues(t, 1670, b.Discount())

	// half up at each percent: 5 paise at 10 % is 0.5 -> 1; 4 paise left at 12.5 % is 0.5 -> 1
	b, err = bill.New(input(unregistered, 3, discounted(1, 5, 1000, 0, 1250)))
	require.NoError(t, err)
	require.EqualValues(t, 3, b.Lines()[0].TaxablePaise)
	require.EqualValues(t, 2, b.Lines()[0].DiscountPaise)

	for name, l := range map[string]bill.LineInput{
		"scheme above what is left": discounted(10, 1000, 0, 10001, 0),
		"trade above 100 %":         discounted(10, 1000, 10001, 0, 0),
		"cash above 100 %":          discounted(10, 1000, 0, 0, 10001),
		"negative scheme":           discounted(10, 1000, 0, -1, 0),
		"negative trade":            discounted(10, 1000, -1, 0, 0),
	} {
		_, err := bill.New(input(unregistered, 0, l))
		require.ErrorIs(t, err, bill.ErrInvalid, name)
	}
}

func TestBill_ChargesTaxedAtTheirSlabOrExempt(t *testing.T) {
	t.Parallel()
	// lines 500000 + 5 % = 525000; freight 10000 at 18 % = 11800; insurance 2000 exempt
	in := input(inState, 538800, line(5000, 5000))
	in.Charges = []bill.ChargeInput{
		{Kind: bill.ChargeFreight, AmountPaise: 10000, GSTRateBps: slab(1800)},
		{Kind: bill.ChargeInsurance, AmountPaise: 2000},
	}
	b, err := bill.New(in)
	require.NoError(t, err)
	require.EqualValues(t, 510000, b.Taxable())
	require.Equal(t, bill.Tax{CGST: 13400, SGST: 13400}, b.Tax())
	require.EqualValues(t, 10000, b.ChargesTaxable())
	require.EqualValues(t, 2000, b.ChargesExempt())
	require.EqualValues(t, 538800, b.Total())
	require.Equal(t, bill.Tax{CGST: 900, SGST: 900}, b.Charges()[0].Tax)
	require.Equal(t, bill.Tax{}, b.Charges()[1].Tax)

	for name, c := range map[string]bill.ChargeInput{
		"unknown kind":        {Kind: "octroi", AmountPaise: 1},
		"zero amount":         {Kind: bill.ChargeFreight},
		"other without label": {Kind: bill.ChargeOther, AmountPaise: 1},
		"label too long":      {Kind: bill.ChargeOther, Label: "0123456789012345678901234567890123456789012345678901234567890", AmountPaise: 1},
		"retired slab":        {Kind: bill.ChargeFreight, AmountPaise: 1, GSTRateBps: slab(1200)},
	} {
		in := input(inState, 525000, line(5000, 5000))
		in.Charges = []bill.ChargeInput{c}
		_, err := bill.New(in)
		require.ErrorIs(t, err, bill.ErrInvalid, name)
	}
	many := input(inState, 525000, line(5000, 5000))
	for range bill.MaxCharges + 1 {
		many.Charges = append(many.Charges, bill.ChargeInput{Kind: bill.ChargePacking, AmountPaise: 1})
	}
	_, err = bill.New(many)
	require.ErrorIs(t, err, bill.ErrInvalid)
}

func TestBill_TCSCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ value, cap int64 }{{100000, 1000}, {100001, 1100}, {0, 0}} {
		l := line(tc.value, tc.value)
		l.Qty = 1
		in := input(unregistered, tc.value+tc.cap, l)
		in.TCSPaise = tc.cap
		b, err := bill.New(in)
		require.NoError(t, err, "value %d", tc.value)
		require.Equal(t, tc.cap, b.TCS())
		require.Equal(t, tc.value+tc.cap, b.Total())

		in.TCSPaise, in.InvoiceTotalPaise = tc.cap+1, tc.value+tc.cap+1
		_, err = bill.New(in)
		require.ErrorIs(t, err, bill.ErrTCSTooHigh, "value %d", tc.value)
	}
	in := input(inState, 525000, line(5000, 5000))
	in.TCSPaise = -1
	_, err := bill.New(in)
	require.ErrorIs(t, err, bill.ErrInvalid)
}

func TestBill_TotalMismatchCarriesParts(t *testing.T) {
	t.Parallel()
	in := input(inState, 1, discounted(100, 5000, 1000, 0, 0))
	in.Charges = []bill.ChargeInput{{Kind: bill.ChargeFreight, AmountPaise: 10000, GSTRateBps: slab(1800)}, {Kind: bill.ChargePacking, AmountPaise: 700}}
	in.TCSPaise = 100
	_, err := bill.New(in)
	var mm *bill.TotalMismatchError
	require.ErrorAs(t, err, &mm)
	p := mm.Parts
	require.Equal(t, bill.ComputedParts{LinesTaxablePaise: 450000, DiscountPaise: 50000, ChargesTaxablePaise: 10000,
		ChargesExemptPaise: 700, TaxPaise: 24300, TCSPaise: 100, TotalPaise: 485100}, p)
	require.Equal(t, p.TotalPaise, p.LinesTaxablePaise+p.ChargesTaxablePaise+p.ChargesExemptPaise+p.TaxPaise+p.TCSPaise+p.RoundOffPaise)
	require.Equal(t, p.TotalPaise, mm.ComputedTotalPaise)
}

func TestBill_UnregisteredSupplierChargesCarryNoTax(t *testing.T) {
	t.Parallel()
	in := input(unregistered, 510000, line(5000, 5000))
	in.Charges = []bill.ChargeInput{{Kind: bill.ChargeFreight, AmountPaise: 10000, GSTRateBps: slab(1800)}}
	b, err := bill.New(in)
	require.NoError(t, err)
	require.Equal(t, bill.Tax{}, b.Tax())
	require.Equal(t, bill.Tax{}, b.Charges()[0].Tax)
	require.EqualValues(t, 510000, b.Total())
}

func TestBill_VarianceStillOnGrossRate(t *testing.T) {
	t.Parallel()
	// the billed rate equals the reference; a 50 % discount is not a rate variance
	b, err := bill.New(input(unregistered, 250000, discounted(100, 5000, 5000, 0, 0)))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewOK, b.Review())
	// a gross rate above the reference holds the bill even when the discount brings the net below it
	l := discounted(100, 6000, 5000, 0, 0)
	l.ReferenceRatePaise = 5000
	b, err = bill.New(input(unregistered, 300000, l))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, b.Review())
}

func TestBill_ChargeSlabIsCheckedWhoeverTheSupplierIs(t *testing.T) {
	t.Parallel()
	for name, terms := range map[string]bill.Terms{"registered": inState, "unregistered": unregistered} {
		for _, bps := range []int{-5, 999999, 700} {
			in := input(terms, 510000, line(5000, 5000))
			in.Charges = []bill.ChargeInput{{Kind: bill.ChargeFreight, AmountPaise: 10000, GSTRateBps: slab(bps)}}
			_, err := bill.New(in)
			require.ErrorIs(t, err, bill.ErrInvalid, "%s supplier, %d bps", name, bps)
		}
	}
}
