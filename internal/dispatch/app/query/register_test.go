package query

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRegisterRow_LateAndDaysInTransitFollowTheBusinessDay(t *testing.T) {
	t.Parallel()
	const ist = 330
	at := func(day, hour int) *time.Time {
		v := time.Date(2026, time.May, day, hour, 0, 0, 0, time.UTC)
		return &v
	}
	now := *at(20, 6)

	// delivered later on the expected day is not late
	row := registerRow(RegisterNote{Status: "delivered", DispatchedAt: at(1, 6), ExpectedAt: at(4, 0), DeliveredAt: at(4, 12)}, now, ist)
	require.False(t, row.Late)
	require.Equal(t, 3, *row.DaysInTransit)

	// 20:00 UTC on the 4th is the 5th in India: late
	row = registerRow(RegisterNote{Status: "delivered", DispatchedAt: at(1, 6), ExpectedAt: at(4, 0), DeliveredAt: at(4, 20)}, now, ist)
	require.True(t, row.Late)

	// still on the way past its day
	row = registerRow(RegisterNote{Status: "in_transit", DispatchedAt: at(18, 6), ExpectedAt: at(19, 0)}, now, ist)
	require.True(t, row.Late)
	require.Equal(t, 2, *row.DaysInTransit)

	// a withdrawn note is never late and has no journey
	row = registerRow(RegisterNote{Status: "withdrawn", ExpectedAt: at(1, 0)}, now, ist)
	require.False(t, row.Late)
	require.Nil(t, row.DaysInTransit)
}
