package attendance_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

const ist = 330

func start(t *testing.T, utc string) *attendance.Day {
	t.Helper()
	at, err := time.Parse(time.RFC3339, utc)
	require.NoError(t, err)
	d, err := attendance.NewDay("d", "t", "m", time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC), at, "", workdaypolicy.Defaults(), ist)
	require.NoError(t, err)
	return d
}

func TestStart_LateAfterGrace(t *testing.T) {
	t.Parallel()
	// 09:30 + 15 minutes of grace, IST
	require.Zero(t, start(t, "2026-12-18T04:15:59Z").Snapshot().LateMinutes)
	require.Equal(t, 1, start(t, "2026-12-18T04:16:00Z").Snapshot().LateMinutes)
}

func TestEnd(t *testing.T) {
	t.Parallel()
	d := start(t, "2026-12-18T04:30:00Z")
	require.ErrorIs(t, d.End(d.Snapshot().StartedAt.Add(-time.Second), ""), attendance.ErrEndBeforeStart)
	require.NoError(t, d.End(d.Snapshot().StartedAt.Add(930*time.Minute), ""))
	require.Equal(t, 930, d.Snapshot().WorkedMinutes)
	require.ErrorIs(t, d.End(d.Snapshot().EndedAt, ""), attendance.ErrAlreadyEnded)
	require.Len(t, d.PullEvents(), 2)
}
