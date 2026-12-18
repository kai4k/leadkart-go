package jobs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Job failure instruments (attribute kind): every failed attempt counts on [FailedCounterName]; the attempt
// that was a job's last also counts on [DiscardedCounterName], because River then gives up on the job for
// good. A discard pages (RiverJobDiscarded, docs/runbooks/worker-down.md).
const (
	FailedCounterName    = "leadkart.jobs.failed"
	DiscardedCounterName = "leadkart.jobs.discarded"
)

// jobsMeterName names the meter of the job instruments.
const jobsMeterName = "leadkart/jobs"

// errorHandler is the River client's [river.ErrorHandler]: it counts and logs, and never changes what River
// does with the job (it returns nil, so River follows its retry schedule).
type errorHandler struct {
	log       *slog.Logger
	failed    metric.Int64Counter
	discarded metric.Int64Counter
}

var _ river.ErrorHandler = (*errorHandler)(nil)

func newErrorHandler(log *slog.Logger, meter metric.Meter) (*errorHandler, error) {
	failed, err := meter.Int64Counter(FailedCounterName,
		metric.WithDescription("River job attempts that returned an error or panicked, by kind."))
	if err != nil {
		return nil, fmt.Errorf("jobs: failed counter: %w", err)
	}
	discarded, err := meter.Int64Counter(DiscardedCounterName,
		metric.WithDescription("River jobs whose last attempt failed, so River discarded them, by kind."))
	if err != nil {
		return nil, fmt.Errorf("jobs: discarded counter: %w", err)
	}
	return &errorHandler{log: log, failed: failed, discarded: discarded}, nil
}

// HandleError counts a failed attempt, and a discard when it was the last.
func (h *errorHandler) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	h.count(ctx, job, "err", err.Error())
	return nil
}

// HandlePanic counts a panicked attempt like a failed one; the trace is logged only on a discard.
func (h *errorHandler) HandlePanic(ctx context.Context, job *rivertype.JobRow, panicVal any, trace string) *river.ErrorHandlerResult {
	h.count(ctx, job, "panic", fmt.Sprint(panicVal), "trace", trace)
	return nil
}

func (h *errorHandler) count(ctx context.Context, job *rivertype.JobRow, cause ...any) {
	kind := metric.WithAttributes(attribute.String("kind", job.Kind))
	h.failed.Add(ctx, 1, kind)
	if job.Attempt < job.MaxAttempts {
		return
	}
	h.discarded.Add(ctx, 1, kind)
	h.log.ErrorContext(ctx, "river job discarded after its last attempt",
		append([]any{"job_id", job.ID, "kind", job.Kind, "attempt", job.Attempt}, cause...)...)
}
