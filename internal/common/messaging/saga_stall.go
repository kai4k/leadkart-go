package messaging

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// SagaStalled reports whether a saga record that is still pending has waited for its confirmation for
// [SagaStallAfter] since it was (re)requested. Derived from the clock on every read, never stored (design X4E §6).
// The one place the rule lives: the purchase read models call it, and the composition root hands it to
// Dispatch as a consignmentnote.StallRule (the domain imports no messaging), so every saga record stalls alike.
func SagaStalled(pending bool, requestedAt, now time.Time) bool {
	return pending && now.Sub(requestedAt) >= SagaStallAfter
}

// SagaStalledGaugeName is the gauge of saga records stalled right now (attribute saga): pending past
// [SagaStallAfter]. The SagaStalled alert fires when it stays above zero (docs/runbooks/dead-letters.md,
// "Stuck sagas").
const SagaStalledGaugeName = "leadkart.saga.stalled"

// SagaStallReadErrorsCounterName counts a saga's failed stall counts (attribute saga): the gauge then
// reports that saga's last value, so the alert does not clear while the database is unreachable.
const SagaStallReadErrorsCounterName = "leadkart.saga.stalled_read_errors"

// sagaStallProbeTimeout bounds one saga's count; a collection must never hang on the database.
const sagaStallProbeTimeout = 3 * time.Second

// StallCounter counts one saga's records still pending that were (re)requested at or before cutoff. Each
// saga-owning module implements it over its own schema (a module's count reads only its own tables).
type StallCounter func(ctx context.Context, cutoff time.Time) (int64, error)

// RegisterSagaStallGauge registers [SagaStalledGaugeName] once for every saga: sagas maps a saga's name to its
// module's counter. The worker merges every module's map and calls this once (a second registration of the
// gauge would report twice).
func RegisterSagaStallGauge(sagas map[string]StallCounter, now func() time.Time, log *slog.Logger) error {
	return registerSagaStallGauge(otel.Meter("leadkart/messaging/sagas"), sagas, now, log)
}

func registerSagaStallGauge(meter metric.Meter, sagas map[string]StallCounter, now func() time.Time, log *slog.Logger) error {
	gauge, err := meter.Int64ObservableGauge(SagaStalledGaugeName,
		metric.WithDescription("Saga records pending past the stall bound (5 minutes since their last request), by saga."))
	if err != nil {
		return fmt.Errorf("messaging: saga stall gauge: %w", err)
	}
	readErrors, err := meter.Int64Counter(SagaStallReadErrorsCounterName,
		metric.WithDescription("Failed saga stall counts, by saga; the gauge reported the saga's last value."))
	if err != nil {
		return fmt.Errorf("messaging: saga stall read errors: %w", err)
	}
	var mu sync.Mutex // a collection by two readers at once
	last := map[string]int64{}
	names := slices.Sorted(maps.Keys(sagas))
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		cutoff := now().Add(-SagaStallAfter)
		for _, name := range names {
			n, err := countStalled(ctx, sagas[name], cutoff)
			if err != nil {
				log.WarnContext(ctx, "saga stall gauge: count unavailable, reporting the last", "saga", name, "err", err)
				readErrors.Add(ctx, 1, metric.WithAttributes(attribute.String("saga", name)))
				mu.Lock()
				v, seen := last[name]
				mu.Unlock()
				if !seen { // never read: no series to keep
					continue
				}
				n = v
			} else {
				mu.Lock()
				last[name] = n
				mu.Unlock()
			}
			o.ObserveInt64(gauge, n, metric.WithAttributes(attribute.String("saga", name)))
		}
		return nil
	}, gauge)
	if err != nil {
		return fmt.Errorf("messaging: register saga stall gauge: %w", err)
	}
	return nil
}

func countStalled(ctx context.Context, count StallCounter, cutoff time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, sagaStallProbeTimeout)
	defer cancel()
	return count(ctx, cutoff)
}
