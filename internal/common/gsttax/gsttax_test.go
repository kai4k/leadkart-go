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
		"same state splits in two":          {"09", "09", 100000, 1200, gsttax.Split{CGST: 6000, SGST: 6000}},
		"odd paisa goes to CGST":            {"09", "09", 3510, 100, gsttax.Split{CGST: 18, SGST: 17}},
		"other state is IGST":               {"06", "09", 100000, 1200, gsttax.Split{IGST: 12000}},
		"nil rate carries no tax":           {"06", "09", 100000, 0, gsttax.Split{}},
		"rounds half up to the paisa":       {"06", "09", 1050, 500, gsttax.Split{IGST: 53}},
		"nothing taxable":                   {"09", "09", 0, 1800, gsttax.Split{}},
		"the heads always add to the total": {"09", "09", 99999, 1800, gsttax.Split{CGST: 9000, SGST: 9000}},
	} {
		got, err := gsttax.Compute(tc.supplier, tc.company, tc.taxable, tc.rate)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}
}

func TestComputeRefuses(t *testing.T) {
	t.Parallel()
	_, err := gsttax.Compute("09", "09", -1, 500)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
	_, err = gsttax.Compute("09", "09", 100, 2900)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
	_, err = gsttax.Compute("", "09", 100, 500)
	require.ErrorIs(t, err, gsttax.ErrInvalid)
}

func TestSplitTotalAndAdd(t *testing.T) {
	t.Parallel()
	a := gsttax.Split{CGST: 1, SGST: 2, IGST: 3}
	require.EqualValues(t, 6, a.Total())
	require.Equal(t, gsttax.Split{CGST: 2, SGST: 4, IGST: 6}, a.Add(a))
}
