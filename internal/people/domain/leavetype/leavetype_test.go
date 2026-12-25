package leavetype

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLeaveType_UnlimitedIgnoresQuota(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	x, err := New("1", "t", Rules{Code: "LWP", Name: "Unpaid", Unlimited: true, YearlyQuotaHalfDays: 10, CarryForwardMaxHalfDays: 4}, now)
	require.NoError(t, err)
	require.Zero(t, x.Snapshot().YearlyQuotaHalfDays)
	require.Zero(t, x.Snapshot().CarryForwardMaxHalfDays)

	changed, err := x.Change(x.Snapshot().Rules, now)
	require.NoError(t, err)
	require.False(t, changed)

	_, err = New("2", "t", Rules{Code: "toolong", Name: "x"}, now)
	require.ErrorIs(t, err, ErrCode)
}
