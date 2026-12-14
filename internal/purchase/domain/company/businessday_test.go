package company_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// The company's business day is the date at the market offset of the company policy (IST, +05:30): an instant
// before 18:30 UTC is that UTC date, from 18:30 UTC on it is the next. The day is a date-only value (midnight UTC),
// whatever the instant's location.
func TestBusinessDay_IsTheDateInTheCompanysTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at   time.Time
		want time.Time
	}{
		{time.Date(2026, 11, 30, 18, 29, 59, 0, time.UTC), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 30, 18, 30, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 1, 1, 0, 0, 0, time.FixedZone("PST", -8*3600)), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
	} {
		got := company.BusinessDay(tc.at)
		require.Equal(t, tc.want, got, "business day of %s", tc.at)
		require.Equal(t, time.UTC, got.Location())
	}
}
