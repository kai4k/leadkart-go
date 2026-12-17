package validate_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

var errAggregate = errors.New("aggregate: invalid")

func TestValidate_NonNegative(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.NonNegative(errAggregate, "paise", 0))
	require.NoError(t, validate.NonNegative(errAggregate, "paise", 5))
	err := validate.NonNegative(errAggregate, "paise", -1)
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "paise must be >= 0 (got -1)")
	require.ErrorIs(t, validate.NonNegative(nil, "paise", -1), validate.ErrInvalid)
}

func TestValidate_DocKey(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"inv/0042", "INV-0042", "inv 0042", " Inv.0042 "} {
		require.Equal(t, "INV0042", validate.DocKey(in), in)
	}
	require.Empty(t, validate.DocKey("--/ "))
}

func TestValidate_Qty(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.Qty(errAggregate, "qty", 1, 1))
	require.NoError(t, validate.Qty(errAggregate, "qty", validate.MaxQty, 1))
	require.NoError(t, validate.Qty(errAggregate, "qty", 0, 0), "a line that may be zero")
	require.ErrorIs(t, validate.Qty(errAggregate, "qty", 0, 1), errAggregate)
	require.ErrorIs(t, validate.Qty(errAggregate, "qty", validate.MaxQty+1, 1), errAggregate)
	require.ErrorIs(t, validate.Qty(nil, "qty", -1, 0), validate.ErrInvalid)
}

func TestValidate_Rate(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.Rate(errAggregate, "rate", 0))
	require.NoError(t, validate.Rate(errAggregate, "rate", validate.MaxRatePaise))
	require.ErrorIs(t, validate.Rate(errAggregate, "rate", -1), errAggregate)
	require.ErrorIs(t, validate.Rate(errAggregate, "rate", validate.MaxRatePaise+1), errAggregate)
	require.ErrorIs(t, validate.Rate(nil, "rate", -1), validate.ErrInvalid)
}

// validate.ErrInvalid is the fieldcheck sentinel itself: a refusal from either package matches both names.
func TestValidate_ErrInvalidIsTheLeafs(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, validate.NonNegative(nil, "paise", -1), fieldcheck.ErrInvalid)
	require.ErrorIs(t, fieldcheck.Positive(nil, "amount", 0), validate.ErrInvalid)
}
