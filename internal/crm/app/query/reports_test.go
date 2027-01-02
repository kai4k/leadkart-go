package query

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func day(n int) time.Time { return time.Date(2026, 1, n, 6, 0, 0, 0, time.UTC) }

func TestFunnelCountsEveryStagePassedAndWhereLeadsWereLost(t *testing.T) {
	t.Parallel()
	rows := funnel([]ReportLead{
		{Stage: "new", Created: day(1)},
		// skipped a stage: still counted as having passed it
		{Stage: "negotiation", Created: day(1), Contacted: day(3), Negotiation: day(9)},
		{Stage: "lost", Created: day(1), Contacted: day(5), Lost: day(6)},
		{Stage: "converted", Source: "imported", Created: day(1), Converted: day(1)},
		// a workbook lead converted here is counted, however close to its arrival
		{Stage: "converted", Source: "imported", ConvertedFrom: "new", Created: day(1), Converted: day(1)},
	}, 330)
	reached := []int64{rows[0].Reached, rows[1].Reached, rows[2].Reached, rows[3].Reached, rows[4].Reached}
	require.Equal(t, []int64{4, 3, 2, 2, 1}, reached)
	require.Equal(t, int64(1), rows[1].LostHere)
	require.Equal(t, int64(7500), *rows[0].ToNextBps)
	require.Equal(t, int64(3), *rows[0].MedianDaysToNext, "2 and 4 days")
	require.Nil(t, rows[1].MedianDaysToNext)
	require.Nil(t, rows[4].ToNextBps)
}

func TestCallHoursFoldsTheOutcomesOfASlot(t *testing.T) {
	t.Parallel()
	require.Equal(t, []CallHourRow{
		{Weekday: 1, Hour: 10, Calls: 4, Connected: 1, ConnectedBps: 2500},
		{Weekday: 2, Hour: 10, Calls: 1},
	}, callHours([]CallSlot{
		{Weekday: 1, Hour: 10, Outcome: "connected", Calls: 1},
		{Weekday: 1, Hour: 10, Outcome: "no_answer", Calls: 3},
		{Weekday: 2, Hour: 10, Outcome: "busy", Calls: 1},
	}))
}

func TestAgeBandEdges(t *testing.T) {
	t.Parallel()
	for days, band := range map[int64]int{0: 0, 7: 0, 8: 1, 30: 1, 31: 2, 90: 2, 91: 3} {
		require.Equal(t, band, ageBand(days), "%d days", days)
	}
}
