package validate_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/validate"
)

var errAggregate = errors.New("aggregate: invalid")

func TestUUID(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.UUID(errAggregate, "id", "0192f4c2-7a10-7000-8000-000000000001"))
	require.ErrorIs(t, validate.UUID(errAggregate, "id", "nope"), errAggregate)
	require.ErrorIs(t, validate.UUID(nil, "id", ""), validate.ErrInvalid)
}

func TestText(t *testing.T) {
	t.Parallel()
	got, err := validate.Text(errAggregate, "reason", "  because ", 10, false)
	require.NoError(t, err)
	require.Equal(t, "because", got)
	_, err = validate.Text(errAggregate, "reason", "  ", 10, false)
	require.ErrorIs(t, err, errAggregate)
	got, err = validate.Text(errAggregate, "reference", "", 10, true)
	require.NoError(t, err)
	require.Empty(t, got)
	_, err = validate.Text(errAggregate, "reason", strings.Repeat("x", 11), 10, false)
	require.ErrorIs(t, err, errAggregate)
}

func TestPositive(t *testing.T) {
	t.Parallel()
	require.NoError(t, validate.Positive(errAggregate, "amount", 1))
	require.ErrorIs(t, validate.Positive(errAggregate, "amount", 0), errAggregate)
	require.ErrorIs(t, validate.Positive(nil, "amount", -1), validate.ErrInvalid)
}
