package attendance_test

import (
	"strings"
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

func TestDay_RefusesWhatItCannotRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	long := strings.Repeat("é", 501)
	begin := func(member, note string) error {
		_, err := attendance.NewDay("d", "t", member, at, at, note, workdaypolicy.Defaults(), ist)
		return err
	}
	require.Error(t, begin("", ""))
	require.ErrorIs(t, begin("m", long), attendance.ErrNote)
	require.NoError(t, begin("m", long[:1000]), "the limit counts characters, not bytes")

	require.ErrorIs(t, attendance.UnmarshalFromDB(attendance.Snapshot{}).End(at, ""), attendance.ErrNotStarted)
	require.ErrorIs(t, start(t, "2026-12-18T04:00:00Z").End(at, long), attendance.ErrNote)
}
