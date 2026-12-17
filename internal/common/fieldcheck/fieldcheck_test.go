package fieldcheck_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

var errAggregate = errors.New("aggregate: invalid")

func TestUUID(t *testing.T) {
	t.Parallel()
	require.NoError(t, fieldcheck.UUID(errAggregate, "id", "0193a1b2-0000-7000-8000-000000000001"))
	require.NoError(t, fieldcheck.UUID(errAggregate, "id", "  0193a1b2-0000-7000-8000-000000000001 "), "outer spaces are trimmed")
	err := fieldcheck.UUID(errAggregate, "id", "not-a-uuid")
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "id must be a uuid")
	require.ErrorIs(t, fieldcheck.UUID(nil, "id", ""), fieldcheck.ErrInvalid, "no sentinel named: the package's own")
}

func TestText(t *testing.T) {
	t.Parallel()
	got, err := fieldcheck.Text(errAggregate, "name", "  Carton Co  ", 20, false)
	require.NoError(t, err)
	require.Equal(t, "Carton Co", got)
	_, err = fieldcheck.Text(errAggregate, "name", "   ", 20, false)
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "name required")
	got, err = fieldcheck.Text(errAggregate, "name", "   ", 20, true)
	require.NoError(t, err, "an optional text may be empty")
	require.Empty(t, got)
	_, err = fieldcheck.Text(errAggregate, "name", strings.Repeat("x", 21), 20, false)
	require.ErrorIs(t, err, errAggregate)
	_, err = fieldcheck.Text(nil, "name", "a\x00b", 20, false)
	require.ErrorIs(t, err, fieldcheck.ErrInvalid, "a NUL is no text")
}

func TestPositive(t *testing.T) {
	t.Parallel()
	require.NoError(t, fieldcheck.Positive(errAggregate, "amount", 1))
	err := fieldcheck.Positive(errAggregate, "amount", 0)
	require.ErrorIs(t, err, errAggregate)
	require.ErrorContains(t, err, "amount must be > 0 (got 0)")
	require.ErrorIs(t, fieldcheck.Positive(errAggregate, "amount", -5), errAggregate)
	require.ErrorIs(t, fieldcheck.Positive(nil, "amount", 0), fieldcheck.ErrInvalid)
}

func TestCalendarDate(t *testing.T) {
	t.Parallel()
	ist := time.FixedZone("IST", 5*3600+1800)
	require.Equal(t, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), fieldcheck.CalendarDate(time.Date(2026, 12, 16, 23, 30, 0, 0, ist)),
		"the wall-clock date, not the UTC one")
}

// Final review contract Minor 7: a refusal names its field and a stable code, so a port answers errors[field] = [code]
// (web rule 12: per-field keys) while errors.Is still matches the caller's sentinel and the message is unchanged.
func TestRefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	base := errors.New("thing: invalid")
	for _, c := range []struct {
		err         error
		field, code string
		msg         string
	}{
		{fieldcheck.UUID(base, "order_id", "nope"), "order_id", "invalid_id", "thing: invalid: order_id must be a uuid"},
		{textErr(fieldcheck.Text(base, "reason", " ", 5, false)), "reason", "required", "thing: invalid: reason required"},
		{textErr(fieldcheck.Text(base, "reason", strings.Repeat("x", 6), 5, false)), "reason", "too_long", ""},
		{textErr(fieldcheck.Text(base, "reason", "a\x00b", 5, false)), "reason", "invalid_characters", ""},
		{fieldcheck.Positive(base, "amount_paise", 0), "amount_paise", "too_small", "thing: invalid: amount_paise must be > 0 (got 0)"},
		{fieldcheck.Invalid(base, "method", "invalid", "method %q not in catalogue", "barter"), "method", "invalid", `thing: invalid: method "barter" not in catalogue`},
	} {
		require.ErrorIs(t, c.err, base)
		fe, ok := fieldcheck.Of(c.err)
		require.True(t, ok, "%v", c.err)
		require.Equal(t, c.field, fe.Field)
		require.Equal(t, c.code, fe.Code)
		if c.msg != "" {
			require.EqualError(t, c.err, c.msg)
		}
	}
	_, ok := fieldcheck.Of(fmt.Errorf("wrapped: %w", base))
	require.False(t, ok, "a bare sentinel names no field")
}

func textErr(_ string, err error) error { return err }
