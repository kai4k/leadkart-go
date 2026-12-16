package messaging

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Each saga's own counter is asked at every collection with the cutoff now − SagaStallAfter, and its count is
// observed under its saga name; a counter that fails is logged and skipped, the others still report.
func TestRegisterSagaStallGauge_ObservesEachSaga(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	var cutoffs []time.Time
	counter := func(n int64) StallCounter {
		return func(_ context.Context, cutoff time.Time) (int64, error) {
			cutoffs = append(cutoffs, cutoff)
			return n, nil
		}
	}
	reader := sdkmetric.NewManualReader()
	var logs strings.Builder
	err := registerSagaStallGauge(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), map[string]StallCounter{
		"purchase.goods_receipt":    counter(2),
		"dispatch.consignment_note": counter(0),
		"purchase.debit_note": func(context.Context, time.Time) (int64, error) {
			return 0, errors.New("statement timeout")
		},
	}, func() time.Time { return now }, slog.New(slog.NewTextHandler(&logs, nil)))
	require.NoError(t, err)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != SagaStalledGaugeName {
				continue
			}
			for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
				s, _ := dp.Attributes.Value("saga")
				got[s.AsString()] = dp.Value
			}
		}
	}
	require.Equal(t, map[string]int64{"purchase.goods_receipt": 2, "dispatch.consignment_note": 0}, got)
	require.Equal(t, []time.Time{now.Add(-SagaStallAfter), now.Add(-SagaStallAfter)}, cutoffs)
	require.Contains(t, logs.String(), "purchase.debit_note")
	require.Contains(t, logs.String(), "statement timeout")
}
