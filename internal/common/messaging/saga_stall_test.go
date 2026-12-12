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
