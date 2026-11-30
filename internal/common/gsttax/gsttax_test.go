package gsttax_test

import (
	"testing"

	"github.com/stretchr/testify/require"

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
	_, err = gsttax.ComputeHeads(false, 1, 2801)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
}

func TestComputeRefuses(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func() error{
		"negative taxable":   func() error { _, err := gsttax.Compute("09", "09", -1, 500); return err },
		"taxable over bound": func() error { _, err := gsttax.Compute("09", "09", gsttax.MaxTaxablePaise+1, 500); return err },
		"rate over 28%":      func() error { _, err := gsttax.Compute("09", "09", 100, 2900); return err },
		"negative rate":      func() error { _, err := gsttax.Compute("09", "09", 100, -1); return err },
		"no supplier state":  func() error { _, err := gsttax.Compute("", "09", 100, 500); return err },
		"no recipient state": func() error { _, err := gsttax.Compute("09", "", 100, 500); return err },
		"tax: negative":      func() error { _, err := gsttax.Tax(-1, 500); return err },
		"tax: bad rate":      func() error { _, err := gsttax.Tax(1, 2801); return err },
		"rates: no state":    func() error { _, err := gsttax.RatesFor("", "09", 500); return err },
		"rates: bad rate":    func() error { _, err := gsttax.RatesFor("09", "09", 2801); return err },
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
