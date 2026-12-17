package messaging

import (
	"context"
	_ "embed" // the gauge's statement lives in sql/, where its plan gate reads it
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/obs"
)

// DeadLettersUnreplayedGaugeName is the gauge of dead letters of the last [DeadLetterGaugeWindow] that no
// replay took, by handler and replay_safe: the dashboard of what is still waiting (the counter
// [DeadLetteredCounterName] is what pages).
const DeadLettersUnreplayedGaugeName = "leadkart.messaging.dead_letters.unreplayed"

// DeadLetterGaugeReadErrorsCounterName counts the gauge's failed reads: the gauge then reports its last
// value, so a dashboard never sees the dead letters vanish while the database is unreachable.
const DeadLetterGaugeReadErrorsCounterName = "leadkart.messaging.dead_letters.unreplayed_read_errors"

// DeadLetterGaugeWindow is how far back the gauge looks. Older dead letters stay in the table (ADR 0071)
// and in the runbook's query; the gauge reports the ones a person may still act on.
const DeadLetterGaugeWindow = 30 * 24 * time.Hour

// deadLetterProbeTimeout bounds one gauge read; a collection must never hang on the database.
const deadLetterProbeTimeout = 3 * time.Second

//go:embed sql/dead_letter_gauges.sql
var deadLetterGaugesSQL string

// unreplayedDeadLettersSQL is the shipped statement (the file's one query, comments dropped).
var unreplayedDeadLettersSQL = shippedQuery(deadLetterGaugesSQL)

// RegisterDeadLetterGauges registers [DeadLettersUnreplayedGaugeName] on the global meter provider. replaySafe
// names the handlers marked with [ReplaySafe]; now is the clock the window is measured from.
func RegisterDeadLetterGauges(ctx context.Context, db obs.RowQuerier, replaySafe []string, now func() time.Time, log *slog.Logger) error {
	return registerDeadLetterGauges(ctx, otel.Meter(deadLetterMeterName), db, replaySafe, now, log)
}

func registerDeadLetterGauges(_ context.Context, meter metric.Meter, db obs.RowQuerier, replaySafe []string, now func() time.Time, log *slog.Logger) error {
	return registerDeadLetterGaugesWith(meter, func(ctx context.Context, since time.Time) ([]string, []int64, error) {
		return unreplayedDeadLetters(ctx, db, since)
	}, replaySafe, now, log)
}

// registerDeadLetterGaugesWith registers the gauge over read, the count of the dead letters since a time.
func registerDeadLetterGaugesWith(meter metric.Meter, read func(context.Context, time.Time) ([]string, []int64, error), replaySafe []string, now func() time.Time, log *slog.Logger) error {
	gauge, err := meter.Int64ObservableGauge(DeadLettersUnreplayedGaugeName,
		metric.WithDescription("Dead letters of the last 30 days that no replay took, by handler and replay_safe."))
	if err != nil {
		return fmt.Errorf("messaging: dead-letter gauge: %w", err)
	}
	readErrors, err := meter.Int64Counter(DeadLetterGaugeReadErrorsCounterName,
		metric.WithDescription("Failed reads of the dead-letter gauge; the gauge reported its last value."))
	if err != nil {
		return fmt.Errorf("messaging: dead-letter gauge read errors: %w", err)
	}
	var mu sync.Mutex // a collection by two readers at once
	var lastHandlers []string
	var lastCounts []int64
	safe := make(map[string]bool, len(replaySafe))
	for _, h := range replaySafe {
		safe[h] = true
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		handlers, counts, err := read(ctx, now().Add(-DeadLetterGaugeWindow))
		mu.Lock()
		if err != nil {
			log.WarnContext(ctx, "dead-letter gauge: count unavailable, reporting the last", "err", err)
			readErrors.Add(ctx, 1)
			handlers, counts = lastHandlers, lastCounts
		} else {
			lastHandlers, lastCounts = handlers, counts
		}
		mu.Unlock()
		for i, h := range handlers {
			o.ObserveInt64(gauge, counts[i], metric.WithAttributes(
				attribute.String("handler", h), attribute.Bool("replay_safe", safe[h])))
		}
		return nil
	}, gauge)
	if err != nil {
		return fmt.Errorf("messaging: register dead-letter gauge: %w", err)
	}
	return nil
}

func unreplayedDeadLetters(ctx context.Context, db obs.RowQuerier, since time.Time) ([]string, []int64, error) {
	ctx, cancel := context.WithTimeout(ctx, deadLetterProbeTimeout)
	defer cancel()
	var handlers []string
	var counts []int64
	if err := db.QueryRow(ctx, unreplayedDeadLettersSQL, since.UTC()).Scan(&handlers, &counts); err != nil {
		return nil, nil, err
	}
	if len(handlers) != len(counts) {
		return nil, nil, fmt.Errorf("messaging: dead-letter gauge read %d handlers and %d counts", len(handlers), len(counts))
	}
	return handlers, counts, nil
}

// shippedQuery is the statement of a one-query .sql file: every line after the "-- name:" header that is
// not a comment, without the closing semicolon.
func shippedQuery(file string) string {
	var body []string
	found := false
	for line := range strings.SplitSeq(file, "\n") {
		switch {
		case !found:
			found = strings.HasPrefix(line, "-- name: ")
		case strings.HasPrefix(strings.TrimSpace(line), "--"):
		default:
			body = append(body, line)
		}
	}
	if !found {
		panic("messaging: an embedded statement file has no -- name: header")
	}
	return strings.TrimSuffix(strings.TrimSpace(strings.Join(body, "\n")), ";")
}
