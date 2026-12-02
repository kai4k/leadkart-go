package gsttax_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
)

func TestCompute(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		supplier, company string
		taxable           int64
		rate              int
		want              gsttax.Split
	}{
		"same state: each head at half the rate": {"09", "09", 100000, 1200, gsttax.Split{CGST: 6000, SGST: 6000}},
		// ₹35.10 at 1%: each head is 17.55 paise → 18; the invoice prints 0.18 + 0.18, not 0.18 + 0.17
		"odd paise: each head rounds on its own": {"09", "09", 3510, 100, gsttax.Split{CGST: 18, SGST: 18}},
		"odd paise between states: one head":     {"06", "09", 3510, 100, gsttax.Split{IGST: 35}},
		"other state is IGST":                    {"06", "09", 100000, 1200, gsttax.Split{IGST: 12000}},
		"nil rate carries no tax":                {"06", "09", 100000, 0, gsttax.Split{}},
		"rounds half up to the paisa":            {"06", "09", 1050, 500, gsttax.Split{IGST: 53}},
		"just under a half rounds down":          {"06", "09", 1049, 500, gsttax.Split{IGST: 52}},
		"nothing taxable":                        {"09", "09", 0, 1800, gsttax.Split{}},
		"18% intra on 999.99":                    {"09", "09", 99999, 1800, gsttax.Split{CGST: 9000, SGST: 9000}},
		"5% intra on 0.33: 0.825 paise per head": {"27", "27", 33, 500, gsttax.Split{CGST: 1, SGST: 1}},
		"5% intra on 0.10: 0.25 paise per head":  {"27", "27", 10, 500, gsttax.Split{}},
		"28% at the largest line":                {"06", "09", gsttax.MaxTaxablePaise, 2800, gsttax.Split{IGST: gsttax.MaxTaxablePaise / 10000 * 2800}},
		// GST 2.0's 40% demerit slab, on the largest line, without overflow
		"40% at the largest line":       {"06", "09", gsttax.MaxTaxablePaise, 4000, gsttax.Split{IGST: gsttax.MaxTaxablePaise / 10000 * 4000}},
		"40% within the state":          {"09", "09", 100000, 4000, gsttax.Split{CGST: 20000, SGST: 20000}},
		"40% on 0.01: 0.2 paise a head": {"09", "09", 1, 4000, gsttax.Split{}},
	} {
		got, err := gsttax.Compute(tc.supplier, tc.company, tc.taxable, tc.rate)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}
}

// ComputeHeads is Compute with the intra/inter-state question already answered: the sales side keeps
// the two state codes on its documents and decides it once (an unknown side is a supply within the state).
func TestComputeHeads(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		intrastate bool
		taxable    int64
		rate       int
		want       gsttax.Split
	}{
		"within the state: each head on its own": {true, 3510, 100, gsttax.Split{CGST: 18, SGST: 18}},
		"between states: one IGST head":          {false, 3510, 100, gsttax.Split{IGST: 35}},
		"nil rate":                               {true, 100000, 0, gsttax.Split{}},
	} {
		got, err := gsttax.ComputeHeads(tc.intrastate, tc.taxable, tc.rate)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
		if tc.intrastate {
			same, err := gsttax.Compute("29", "29", tc.taxable, tc.rate)
			require.NoError(t, err)
			require.Equal(t, same, got, name+": the one rule")
		}
	}
	_, err := gsttax.ComputeHeads(true, -1, 500)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
	_, err = gsttax.ComputeHeads(false, 1, 4001)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
}

// The bound of the arithmetic is the highest GST 2.0 slab, the one the company rate list takes.
func TestMaxRateIsTheHighestSlab(t *testing.T) {
	t.Parallel()
	slabs := commercepolicy.GSTSlabsBps()
	require.Equal(t, gsttax.MaxRateBps, slabs[len(slabs)-1])
	require.Equal(t, commercepolicy.MaxGSTRateBps, gsttax.MaxRateBps)
	for _, s := range slabs {
		_, err := gsttax.ComputeHeads(true, 1000, s)
		require.NoError(t, err, "slab %d", s)
	}
}

// Sales is ComputeHeads and RoundOff as the sales documents take them.
func TestSales(t *testing.T) {
	t.Parallel()
	c, s, i, err := gsttax.Sales{}.LineTax(true, 3510, 100)
	require.NoError(t, err)
	require.Equal(t, [3]int64{18, 18, 0}, [3]int64{c, s, i})
	_, _, i, err = gsttax.Sales{}.LineTax(false, 3510, 100)
	require.NoError(t, err)
	require.EqualValues(t, 35, i)
	require.EqualValues(t, -45, gsttax.Sales{}.RoundOff(3545))
}

func TestComputeRefuses(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func() error{
		"negative taxable":   func() error { _, err := gsttax.Compute("09", "09", -1, 500); return err },
		"taxable over bound": func() error { _, err := gsttax.Compute("09", "09", gsttax.MaxTaxablePaise+1, 500); return err },
		"rate over 40%":      func() error { _, err := gsttax.Compute("09", "09", 100, 4001); return err },
		"negative rate":      func() error { _, err := gsttax.Compute("09", "09", 100, -1); return err },
		"no supplier state":  func() error { _, err := gsttax.Compute("", "09", 100, 500); return err },
		"no recipient state": func() error { _, err := gsttax.Compute("09", "", 100, 500); return err },
		"tax: negative":      func() error { _, err := gsttax.Tax(-1, 500); return err },
		"tax: bad rate":      func() error { _, err := gsttax.Tax(1, 4001); return err },
		"rates: no state":    func() error { _, err := gsttax.RatesFor("", "09", 500); return err },
		"rates: bad rate":    func() error { _, err := gsttax.RatesFor("09", "09", 4001); return err },
	} {
		require.ErrorIs(t, call(), gsttax.ErrInvalid, name)
	}
}

func TestTax(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taxable int64
		rate    int
		want    int64
	}{
		"12% of 1000.00":     {100000, 1200, 12000},
		"half paisa goes up": {1050, 500, 53},
		"nil rate":           {100000, 0, 0},
	} {
		got, err := gsttax.Tax(tc.taxable, tc.rate)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}
}

func TestRatesFor(t *testing.T) {
	t.Parallel()
	got, err := gsttax.RatesFor("09", "09", 1200)
	require.NoError(t, err)
	require.Equal(t, gsttax.Rates{CGSTBps: 600, SGSTBps: 600}, got)
	got, err = gsttax.RatesFor("06", "09", 1200)
	require.NoError(t, err)
	require.Equal(t, gsttax.Rates{IGSTBps: 1200}, got)
	// an odd basis point (a cess-free 0.25% slab) still adds back to the rate
	got, err = gsttax.RatesFor("09", "09", 25)
	require.NoError(t, err)
	require.Equal(t, 25, got.CGSTBps+got.SGSTBps)
}

func TestRoundOff(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ total, want int64 }{
		"38 paise up to the rupee":      {223962, 38},
		"49 paise down":                 {223949, -49},
		"exactly half goes up":          {223950, 50},
		"a whole rupee needs none":      {224000, 0},
		"one paisa down":                {100001, -1},
		"negative mirrors the positive": {-223962, -38},
	} {
		got := gsttax.RoundOff(tc.total)
		require.Equal(t, tc.want, got, name)
		require.Zero(t, (tc.total+got)%100, name)
	}
}

func TestSplitTotalAndAdd(t *testing.T) {
	t.Parallel()
	a := gsttax.Split{CGST: 1, SGST: 2, IGST: 3}
	require.EqualValues(t, 6, a.Total())
	require.Equal(t, gsttax.Split{CGST: 2, SGST: 4, IGST: 6}, a.Add(a))
	require.True(t, gsttax.Intrastate("27", "27"))
	require.False(t, gsttax.Intrastate("27", "29"))
}
