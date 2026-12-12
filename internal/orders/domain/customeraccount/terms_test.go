package customeraccount_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// One bound for the create-and-update path, the import's account and the row reader.
func TestParseTermsDays_BoundIsMaxTermsDays(t *testing.T) {
	t.Parallel()
	top := strconv.Itoa(customeraccount.MaxTermsDays)
	over := strconv.Itoa(customeraccount.MaxTermsDays + 1)

	days, bad := customeraccount.ParseTermsDays(top)
	require.Nil(t, bad)
	require.Equal(t, customeraccount.MaxTermsDays, days)
	_, bad = customeraccount.ParseTermsDays(over)
	require.NotNil(t, bad)
	require.Equal(t, bulkimport.CodeInvalid, bad.Code)

	// Change takes the same bound.
	a := newAccount(t)
	in := customeraccount.ChangeInput{Hold: customeraccount.HoldAuto, Reason: "x", By: membership.ID("m1"), Now: day("2026-12-10")}
	in.TermsDays = ptr(customeraccount.MaxTermsDays)
	require.NoError(t, a.Change(in))
	in.TermsDays = ptr(customeraccount.MaxTermsDays + 1)
	require.ErrorIs(t, a.Change(in), customeraccount.ErrInvalid)
}

func TestParseTermsDays_Shapes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{"0": 0, "\t30": 30, "45.0": 45, "365": 365} {
		got, bad := customeraccount.ParseTermsDays(in)
		require.Nil(t, bad, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "-1", "366", "30.5", "abc", "1e2"} {
		_, bad := customeraccount.ParseTermsDays(in)
		require.NotNil(t, bad, in)
	}
}
