package messaging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// flakyCounts answers one handler's count, then fails every read after the first.
func flakyCounts() func(context.Context, time.Time) ([]string, []int64, error) {
	reads := 0
	return func(context.Context, time.Time) ([]string, []int64, error) {
		reads++
		if reads > 1 {
			return nil, nil, errors.New("connection refused")
		}
		return []string{"orders.reserve"}, []int64{4}, nil
	}
}

// Review ops minor: a gauge read that fails keeps the series at its last value (a dashboard never sees
// the dead letters vanish) and counts the failure.
func TestDeadLetterGauge_AFailedReadKeepsTheLastValueAndCountsTheError(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	if err := registerDeadLetterGaugesWith(meter, flakyCounts(), nil, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	for read := 1; read <= 2; read++ {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &rm); err != nil {
			t.Fatal(err)
		}
		var gauge, errs int64
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				switch m.Name {
				case DeadLettersUnreplayedGaugeName:
					for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
						gauge += dp.Value
					}
				case DeadLetterGaugeReadErrorsCounterName:
					for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
						errs += dp.Value
					}
				}
			}
		}
		if gauge != 4 || errs != int64(read-1) {
			t.Fatalf("read %d: gauge %d, read errors %d; want 4 and %d", read, gauge, errs, read-1)
		}
	}
}
