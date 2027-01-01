package stockchange_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
)

var at = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func pending(t *testing.T) *stockchange.Change {
	t.Helper()
	c, err := stockchange.New(stockchange.Snapshot{
		ID: "c1", TenantID: "t1", BatchID: "b1", Type: batch.MovementWriteOff, Quantity: 2,
		Reason: "broken", RequestedBy: "asker",
	}, at)
	require.NoError(t, err)
	return c
}

func TestChange_Decisions(t *testing.T) {
	t.Parallel()
	now := at

	c := pending(t)
	require.ErrorIs(t, c.Approve("asker", "m", now), stockchange.ErrOwnRequest)
	require.ErrorIs(t, c.Reject("asker", "no", now), stockchange.ErrOwnRequest)
	require.ErrorIs(t, c.Withdraw("other", now), stockchange.ErrNotRequester)
	require.ErrorIs(t, c.Reject("other", " ", now), stockchange.ErrInvalid)
	require.NoError(t, c.Approve("other", "m", now))
	require.Equal(t, stockchange.Approved, c.Snapshot().State)
	require.ErrorIs(t, c.Approve("third", "m", now), stockchange.ErrNotPending)
	require.ErrorIs(t, c.Withdraw("asker", now), stockchange.ErrNotPending)

	require.NoError(t, pending(t).Withdraw("asker", now))
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	ok := pending(t).Snapshot()
	for name, mutate := range map[string]func(*stockchange.Snapshot){
		"quarantine is not a change":   func(s *stockchange.Snapshot) { s.Type = batch.MovementQuarantine },
		"no quantity":                  func(s *stockchange.Snapshot) { s.Quantity = 0 },
		"blank reason":                 func(s *stockchange.Snapshot) { s.Reason = "  " },
		"adjustment without direction": func(s *stockchange.Snapshot) { s.Type = batch.MovementAdjustment },
	} {
		s := ok
		mutate(&s)
		_, err := stockchange.New(s, at)
		require.Error(t, err, name)
	}
}
