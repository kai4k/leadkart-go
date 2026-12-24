package stockcount_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

var now = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func newCount(t *testing.T) *stockcount.Count {
	t.Helper()
	c, err := stockcount.New("c1", "t1", "starter", []batch.ID{"b2", "b1", "b3"}, now)
	require.NoError(t, err)
	return c
}

func TestCount_New(t *testing.T) {
	t.Parallel()
	_, err := stockcount.New("c1", "t1", "starter", nil, now)
	require.ErrorIs(t, err, stockcount.ErrInvalid)
	_, err = stockcount.New("c1", "t1", "starter", make([]batch.ID, stockcount.MaxLines+1), now)
	require.ErrorIs(t, err, stockcount.ErrInvalid)
}

func TestCount_Lifecycle(t *testing.T) {
	t.Parallel()
	c := newCount(t)
	require.ErrorIs(t, c.Submit("counter", now), stockcount.ErrInvalid, "nothing counted")
	require.ErrorIs(t, c.Record("starter", "b9", 1, 1), stockcount.ErrLineNotFound)
	require.ErrorIs(t, c.Record("starter", "b1", 1, -1), stockcount.ErrInvalid)
	require.NoError(t, c.Record("starter", "b2", 10, 7))
	require.NoError(t, c.Record("starter", "b1", 5, 8))
	require.NoError(t, c.Record("starter", "b3", 4, 4))
	assert.Len(t, c.Changed(), 3)

	diff := c.Differences()
	require.Len(t, diff, 2, "an equal line is not adjusted")
	assert.Equal(t, batch.ID("b1"), diff[0].BatchID)
	assert.Equal(t, int64(3), diff[0].Difference())
	assert.Equal(t, int64(-3), diff[1].Difference())

	require.ErrorIs(t, c.Post("approver", now), stockcount.ErrWrongState)
	require.NoError(t, c.Submit("counter", now))
	require.ErrorIs(t, c.Record("starter", "b1", 5, 5), stockcount.ErrWrongState)
	require.ErrorIs(t, c.Post("counter", now), stockcount.ErrOwnCount)
	require.ErrorIs(t, c.Return("counter", "x"), stockcount.ErrOwnCount)
	require.ErrorIs(t, c.Return("approver", " "), stockcount.ErrInvalid)
	require.NoError(t, c.Return("approver", "recount b1"))
	assert.Equal(t, stockcount.Open, c.Snapshot().State)
	assert.Empty(t, c.Snapshot().SubmittedBy)

	require.NoError(t, c.Submit("counter", now))
	require.NoError(t, c.Post("approver", now))
	require.ErrorIs(t, c.Cancel("counter", now), stockcount.ErrWrongState)
}

func TestCount_Cancel(t *testing.T) {
	t.Parallel()
	c := newCount(t)
	require.NoError(t, c.Cancel("starter", now))
	assert.Equal(t, stockcount.Cancelled, c.Snapshot().State)
}
