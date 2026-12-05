package argon2

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// The launch gate watches the password-work gate (review PSR-I1): how many checks hold
// a slot, how many wait for one, and how many were refused (each a 503). A sign-in
// flood shows as a rising queue and refusals before it shows as an outage.
//
// The gate runs on synctest's virtual clock: the second check's queue timeout cannot
// expire while the test reads the gauges, however long the scheduler leaves this
// goroutine off the CPU (with the wall clock, 50 ms of preemption between "queued" and
// the read was enough to see the queue already empty).
func TestGate_ReportsSlotsInUseTheQueueAndRefusals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		g := NewGate(1, 50*time.Millisecond, WithMeter(provider.Meter("test")))

		release, err := g.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		refused := make(chan error, 1)
		go func() {
			_, err := g.Acquire(WithPerson(t.Context(), "second"))
			refused <- err
		}()
		synctest.Wait() // the second check is parked in the queue; virtual time has not moved
		if inUse, waiting := gaugesOf(t, reader); inUse != 1 || waiting != 1 {
			t.Fatalf("in use %d, waiting %d; want 1 and 1", inUse, waiting)
		}
		if err := <-refused; !errors.Is(err, ErrBusy) {
			t.Fatalf("second check: %v, want ErrBusy after the queue timeout", err)
		}
		release()
		if busy := busyOf(t, reader); busy != 1 {
			t.Fatalf("refusals counted %d, want 1", busy)
		}
		if inUse, waiting := gaugesOf(t, reader); inUse != 0 || waiting != 0 {
			t.Fatalf("after release: in use %d, waiting %d; want 0 and 0", inUse, waiting)
		}
	})
}

func collect(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	return rm
}

func gaugesOf(t *testing.T, reader *sdkmetric.ManualReader) (inUse, waiting int64) {
	t.Helper()
	for _, sm := range collect(t, reader).ScopeMetrics {
		for _, m := range sm.Metrics {
			g, ok := m.Data.(metricdata.Gauge[int64])
			if !ok || len(g.DataPoints) == 0 {
				continue
			}
			switch m.Name {
			case "leadkart.identity.argon2.in_use":
				inUse = g.DataPoints[0].Value
			case "leadkart.identity.argon2.waiting":
				waiting = g.DataPoints[0].Value
			}
		}
	}
	return inUse, waiting
}

func busyOf(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var n int64
	for _, sm := range collect(t, reader).ScopeMetrics {
		for _, m := range sm.Metrics {
			if s, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.identity.argon2.busy" {
				for _, dp := range s.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}
