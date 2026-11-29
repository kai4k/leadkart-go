package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func TestTargetSetTitle_NamesTheMonthAndTheAmountInLakhs(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Your 2026-12 target: Rs 6,50,000", subscribers.TargetSetTitle("2026-12", 65_000_000))
	require.Equal(t, "Your 2026-12 target: Rs 950", subscribers.TargetSetTitle("2026-12", 95_000))
	require.Equal(t, "Your 2027-01 target: Rs 1,20,00,000", subscribers.TargetSetTitle("2027-01", 1_200_000_000))
}
