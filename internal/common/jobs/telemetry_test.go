package jobs

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// sumsByKind reads one counter's points by their kind attribute.
func sumsByKind(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				k, _ := dp.Attributes.Value("kind")
				out[k.AsString()] += dp.Value
			}
		}
	}
	return out
}

// Every failed attempt is counted by kind; the attempt that was the job's last is also counted as a
// discard and logged at ERROR with the job id and kind (River gives up on it).
func TestJobsErrorHandler_CountsDiscardOnLastAttempt(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	var buf strings.Builder
	h, err := newErrorHandler(slog.New(slog.NewTextHandler(&buf, nil)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	boom := errors.New("boom")
	h.HandleError(ctx, &rivertype.JobRow{ID: 41, Kind: "purchase.saga_retry", Attempt: 1, MaxAttempts: 3}, boom)
	h.HandleError(ctx, &rivertype.JobRow{ID: 41, Kind: "purchase.saga_retry", Attempt: 3, MaxAttempts: 3}, boom)
	h.HandlePanic(ctx, &rivertype.JobRow{ID: 42, Kind: "inventory.rescan", Attempt: 25, MaxAttempts: 25}, "nil map", "trace")

	if got := sumsByKind(t, reader, FailedCounterName); got["purchase.saga_retry"] != 2 || got["inventory.rescan"] != 1 {
		t.Fatalf("%s = %v, want purchase.saga_retry 2, inventory.rescan 1", FailedCounterName, got)
	}
	if got := sumsByKind(t, reader, DiscardedCounterName); got["purchase.saga_retry"] != 1 || got["inventory.rescan"] != 1 {
		t.Fatalf("%s = %v, want one discard of each kind", DiscardedCounterName, got)
	}
	logs := buf.String()
	if n := strings.Count(logs, "level=ERROR"); n != 2 {
		t.Fatalf("%d ERROR lines, want 2 (one per discard):\n%s", n, logs)
	}
	if !strings.Contains(logs, "job_id=41") || !strings.Contains(logs, "kind=purchase.saga_retry") ||
		!strings.Contains(logs, "job_id=42") || !strings.Contains(logs, "kind=inventory.rescan") {
		t.Fatalf("the discard lines must name the job id and kind:\n%s", logs)
	}
}

// Round 3, N-2: the River configuration NewClient builds the client from installs the counting error handler (without it a failing job is
// never counted and the discard alert is blind).
func TestNewClient_InstallsTheCountingErrorHandler(t *testing.T) {
	t.Parallel()
	rcfg, err := riverConfig(Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Workers: river.NewWorkers()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rcfg.ErrorHandler.(*errorHandler); !ok {
		t.Fatalf("the client's ErrorHandler is %T, want the counting *errorHandler", rcfg.ErrorHandler)
	}
}
