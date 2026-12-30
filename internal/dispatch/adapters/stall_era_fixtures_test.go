//go:build integration

package adapters_test

import (
	"sync/atomic"
	"time"
)

// stallEras hands each stall test its own clock (round 3, N-4): the same instant every time would let two tests (or
// two runs in one process, -count=2, parallel subtests) count each other's pending rows through the gauge's
// count across every company. An era is one day, so the 2000 and 2002 dates the rows need stay valid.
var stallEras atomic.Int64

// stallEra answers a clock no other stall test of this process has used.
func stallEra() time.Time {
	return time.Date(2001, 3, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(stallEras.Add(1)) * 24 * time.Hour)
}
