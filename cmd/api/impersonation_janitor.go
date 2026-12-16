// impersonation_janitor.go — the one writer of the impersonation end events the process notices
// itself (review AUD N2-4, ADR 0087): a session that expired, and a session the request gate ended
// because its operator's stamp rotated or the operator signed in elsewhere. No request path writes
// them: a lookup treats an expired session as gone and writes nothing, and the gate only takes the
// session out and queues its end.
package main

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// impersonationJanitorInterval is how often the janitor takes the expired sessions out and writes
// their end events.
const impersonationJanitorInterval = 30 * time.Second

// implicitEndQueueCapacity bounds the ends the gate queued that the janitor has not written yet. Past
// it an end is counted and logged, not written: the session is already out of the store, and its TTL
// and start event bound it (ADR 0087).
const implicitEndQueueCapacity = 256

// impersonationEndRecorder writes a session's end event with its reason
// (command.ImpersonationEndRecorder).
type impersonationEndRecorder interface {
	Record(ctx context.Context, sess impersonation.Session, why impersonation.EndReason) error
}

// implicitEnd is a session the gate ended, and why.
type implicitEnd struct {
	session impersonation.Session
	why     impersonation.EndReason
}

// impersonationJanitor is one goroutine (serve), started with the API server and stopped with it.
type impersonationJanitor struct {
	store    impersonation.Store
	recorder impersonationEndRecorder
	log      *slog.Logger
	queue    chan implicitEnd
	dropped  metric.Int64Counter
	interval time.Duration
}

// newImpersonationJanitor wires the janitor. A queued end that does not fit increments
// leadkart.api.impersonation_end_dropped and is logged at WARN.
func newImpersonationJanitor(store impersonation.Store, recorder impersonationEndRecorder, log *slog.Logger, meter metric.Meter) *impersonationJanitor {
	if store == nil || recorder == nil || log == nil || meter == nil {
		panic("main: newImpersonationJanitor store, recorder, log and meter required")
	}
	dropped, err := meter.Int64Counter("leadkart.api.impersonation_end_dropped",
		metric.WithDescription("Impersonation ends the gate noticed that did not fit the janitor's queue: no end event written (ADR 0087)"))
	if err != nil {
		log.Error("impersonation janitor: cannot create the dropped counter", "err", err)
	}
	return &impersonationJanitor{
		store: store, recorder: recorder, log: log, dropped: dropped, interval: impersonationJanitorInterval,
		queue: make(chan implicitEnd, implicitEndQueueCapacity), // arch-test:bounded-justified — the named cap, 256
	}
}

// enqueue queues the end of a session the gate already took out of the store, never waiting: a full
// queue counts and logs the end instead. It is the validator's implicit-end hook.
func (j *impersonationJanitor) enqueue(ctx context.Context, sess impersonation.Session, why impersonation.EndReason) {
	select {
	case j.queue <- implicitEnd{session: sess, why: why}:
	default:
		if j.dropped != nil {
			j.dropped.Add(ctx, 1, metric.WithAttributes(attribute.String("end_reason", string(why))))
		}
		j.log.WarnContext(ctx, "impersonation janitor: queue full, end event not written",
			"session_id", sess.ID(), "end_reason", string(why))
	}
}

// serve writes the queued ends as they come and, every interval, the expired sessions' ends, until ctx
// is done.
func (j *impersonationJanitor) serve(ctx context.Context) {
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-j.queue:
			j.write(ctx, e.session, e.why)
		case <-ticker.C:
			j.tick(ctx)
		}
	}
}

// tick writes every queued end, then takes each expired session out and writes its end, reason
// expired. The take is atomic: a session an end command or the gate took first is not written twice.
// Both loops stop between ends once ctx is done, so a down database cannot hold shutdown one stalled
// write after another (review AUD N3-2); an end left unwritten is bounded by the session's TTL and its
// start event (ADR 0087).
func (j *impersonationJanitor) tick(ctx context.Context) {
	if !j.drain(ctx) {
		return
	}
	expired, err := j.store.ListExpired(ctx)
	if err != nil {
		j.log.ErrorContext(ctx, "impersonation janitor: list expired sessions", "err", err)
		return
	}
	for _, s := range expired {
		if ctx.Err() != nil {
			return
		}
		taken, err := j.store.Remove(ctx, s.ID(), impersonation.EndExpired)
		if err != nil {
			continue // another end took it first (an END, or the gate): that end writes its own event
		}
		j.write(ctx, taken, impersonation.EndExpired)
	}
}

// drain writes the queued ends until the queue is empty (true) or ctx is done (false).
func (j *impersonationJanitor) drain(ctx context.Context) bool {
	for ctx.Err() == nil {
		select {
		case e := <-j.queue:
			j.write(ctx, e.session, e.why)
		default:
			return true
		}
	}
	return false
}

// write records one end event; a failure is logged at ERROR (the session is already out of the store).
func (j *impersonationJanitor) write(ctx context.Context, sess impersonation.Session, why impersonation.EndReason) {
	if err := j.recorder.Record(ctx, sess, why); err != nil {
		j.log.ErrorContext(ctx, "impersonation janitor: end event not written", "session_id", sess.ID(), "end_reason", string(why), "err", err)
	}
}
