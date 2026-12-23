//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.

package messaging_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
)

// The gauge counts, per handler, the dead letters of the last 30 days that no replay took: a replayed one
// and one 31 days old are not counted.
func TestDeadLetterGauges_CountsOnlyUnreplayedInTheWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := sharedPG.Pool(t)
	now := time.Now().UTC().Truncate(time.Second)
	handler := "gauge.window." + uuid.NewString()

	messagingtest.SeedDeadLetter(ctx, t, pool, handler, now.Add(-time.Hour))
	replayed := messagingtest.SeedDeadLetter(ctx, t, pool, handler, now.Add(-2*time.Hour))
	messagingtest.SeedDeadLetter(ctx, t, pool, handler, now.Add(-31*24*time.Hour))
	messagingtest.SeedReplay(ctx, t, pool, replayed, handler, now)

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	require.NoError(t, messaging.RegisterDeadLetterGaugesOn(ctx, meter, pool, []string{handler}, func() time.Time { return now }, silentLog()))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var got []string
	var value int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != messaging.DeadLettersUnreplayedGaugeName {
				continue
			}
			for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
				h, _ := dp.Attributes.Value("handler")
				if h.AsString() != handler {
					continue
				}
				rs, _ := dp.Attributes.Value("replay_safe")
				got = append(got, rs.String())
				value = dp.Value
			}
		}
	}
	require.Equal(t, []string{"true"}, got, "one point for the handler, marked replay-safe")
	require.Equal(t, int64(1), value, "the recent unreplayed dead letter only")
}
