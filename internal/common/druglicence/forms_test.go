package druglicence_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/druglicence"
)

func TestDrugLicence_FormsAndValidity(t *testing.T) {
	t.Parallel()

	for _, f := range druglicence.Forms {
		got, ok := druglicence.ParseForm(string(f))
		require.True(t, ok, f)
		require.Equal(t, f, got)
	}
	_, ok := druglicence.ParseForm("22B")
	require.False(t, ok)

	forms, err := druglicence.ParseForms([]string{"20B", "21B"})
	require.NoError(t, err)
	require.Equal(t, []druglicence.Form{"20B", "21B"}, forms)

	for name, tc := range map[string]struct {
		in   []string
		want error
	}{
		"none":      {nil, druglicence.ErrFormsRequired},
		"five":      {[]string{"20B", "21B", "20C", "21C", "20D"}, druglicence.ErrFormsTooMany},
		"unknown":   {[]string{"20B", "99"}, druglicence.ErrFormUnknown},
		"duplicate": {[]string{"20B", "20B"}, druglicence.ErrFormDuplicate},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := druglicence.ParseForms(tc.in)
			require.ErrorIs(t, err, tc.want)
		})
	}

	day := func(d int) time.Time { return time.Date(2026, 4, d, 0, 0, 0, 0, time.UTC) }
	to := day(20)
	v, err := druglicence.NewValidity(day(10), &to)
	require.NoError(t, err)
	require.False(t, v.Covers(day(9)))
	require.True(t, v.Covers(day(10)), "first day")
	require.True(t, v.Covers(day(20)), "last day")
	require.False(t, v.Covers(day(21)))

	open, err := druglicence.NewValidity(day(10), nil)
	require.NoError(t, err)
	require.True(t, open.Covers(time.Date(2090, 1, 1, 0, 0, 0, 0, time.UTC)))

	before := day(9)
	_, err = druglicence.NewValidity(day(10), &before)
	require.ErrorIs(t, err, druglicence.ErrValidToBeforeFrom)
}
