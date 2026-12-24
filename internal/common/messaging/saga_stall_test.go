package messaging

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSagaStalled(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	require.True(t, SagaStalled(true, now.Add(-SagaStallAfter), now))
	require.False(t, SagaStalled(true, now.Add(-SagaStallAfter+time.Second), now))
	require.False(t, SagaStalled(false, now.Add(-time.Hour), now), "a settled document is never stalled")
}

// A Pending saga record reads stalled only after every hop of the longest saga could have spent its whole retry
// budget on the shared lane (design X4E §6): dispatch settles in SagaMaxHops sequential hops.
func TestSagaStallAfter_ExceedsTheRetryBudget(t *testing.T) {
	t.Parallel()
	require.Equal(t, 4, SagaMaxHops)
	require.Greater(t, SagaStallAfter, SagaMaxHops*RetryBudget(DefaultRetry, defaultHandlerTimeout))
	require.Equal(t, 5*time.Minute, SagaStallAfter)
}
