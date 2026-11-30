package order_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

func TestOrder_SnapshotCreditTerms(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.Nil(t, o.CreditTermsDays())
	require.ErrorIs(t, o.SnapshotCreditTerms(366), order.ErrInvalid)
	require.ErrorIs(t, o.SnapshotCreditTerms(-1), order.ErrInvalid)
	require.NoError(t, o.SnapshotCreditTerms(45))
	require.NoError(t, o.SnapshotCreditTerms(90), "a second call is a no-op: the terms are snapshotted once")
	require.Equal(t, 45, *o.CreditTermsDays())
}

func TestOrder_RecordCreditOverride(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.ErrorIs(t, o.RecordCreditOverride("m1", "  ", fixedNow()), order.ErrInvalid)
	require.NoError(t, o.RecordCreditOverride("m1", " owner approved ", fixedNow()))
	by, reason, at := o.CreditOverride()
	require.EqualValues(t, "m1", by)
	require.Equal(t, "owner approved", reason)
	require.NotNil(t, at)
}
