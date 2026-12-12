package validate_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

var errAggregate = errors.New("aggregate: invalid")

// A refusal matches the sentinel the caller named, or this package's own when it named none.
func TestValidate_UUID(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.UUID(errAggregate, "id", "0193a1b2-0000-7000-8000-000000000001"))
	require.NoError(t, validate.UUID(errAggregate, "id", "  0193a1b2-0000-7000-8000-000000000001 "), "outer spaces are trimmed")
	err := validate.UUID(errAggregate, "id", "not-a-uuid")
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "id must be a uuid")
	require.ErrorIs(t, validate.UUID(nil, "id", ""), validate.ErrInvalid, "no sentinel named: the package's own")
}

func TestValidate_Text(t *testing.T) {
	t.Parallel()
	got, err := validate.Text(errAggregate, "name", "  Carton Co  ", 20, false)
	require.NoError(t, err)
	require.Equal(t, "Carton Co", got, "the trimmed text")

	_, err = validate.Text(errAggregate, "name", "   ", 20, false)
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "name required")
	got, err = validate.Text(errAggregate, "name", "   ", 20, true)
	require.NoError(t, err, "an optional text may be empty")
	require.Empty(t, got)

	_, err = validate.Text(errAggregate, "name", strings.Repeat("x", 21), 20, false)
	require.ErrorIs(t, err, errAggregate)
	_, err = validate.Text(nil, "name", "a\x00b", 20, false)
	require.ErrorIs(t, err, validate.ErrInvalid, "a NUL is no text")
}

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

func TestValidate_Positive(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.Positive(errAggregate, "amount", 1))
	err := validate.Positive(errAggregate, "amount", 0)
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "amount must be > 0 (got 0)")
	require.ErrorIs(t, validate.Positive(errAggregate, "amount", -5), errAggregate)
	require.ErrorIs(t, validate.Positive(nil, "amount", 0), validate.ErrInvalid)
}
