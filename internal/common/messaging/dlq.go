package messaging

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	wmw "github.com/ThreeDotsLabs/watermill/message/router/middleware"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

// DeadLetteredCounterName is the counter of poisoned messages, one per persist (the metric ADR 0071
// promised): attributes handler, topic and replay_safe. An increment with replay_safe=false is a dead
// letter the replay job never delivers, so it waits for a person (docs/runbooks/dead-letters.md).
const DeadLetteredCounterName = "leadkart.messaging.dead_lettered"

// deadLetterMeterName names the meter of the dead-letter instruments.
const deadLetterMeterName = "leadkart/messaging/dead_letters"

// deadLetterStore is the one pool method the writer needs.
type deadLetterStore interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// DeadLetterWriter persists poisoned messages (salvaged to
// [DeadLetterTopic] by the PoisonQueue middleware) into
// common.dead_letter for inspection and replay, and counts each one on
// [DeadLetteredCounterName].
//
// Mirrors [audit.Writer]: raw pgx against a common table (no
// common sqlc target yet), and best-effort — a failed DLQ write
// is logged and acked, never retried. Retrying a DLQ write would risk a
// loop (the DLQ has no DLQ), and losing a single poison record must not
// wedge the consumer.
type DeadLetterWriter struct {
	pool       deadLetterStore
	log        *slog.Logger
	now        func() time.Time
	replaySafe map[string]bool
	counter    metric.Int64Counter
}

// NewDeadLetterWriter wires the persister. now is injected for testable
// timestamps; pass time.Now in production. replaySafe names the handlers marked
// with [ReplaySafe] ([ReplaySafeHandlerNames]); each persist is counted with
// replay_safe taken from it, so an alert pages only for the dead letters the
// replay job will never deliver.
func NewDeadLetterWriter(pool *pgxpool.Pool, log *slog.Logger, now func() time.Time, replaySafe []string) *DeadLetterWriter {
	if pool == nil {
		panic("messaging: NewDeadLetterWriter requires pool, log, now")
	}
	return newDeadLetterWriter(pool, log, now, replaySafe, otel.Meter(deadLetterMeterName))
}

func newDeadLetterWriter(pool deadLetterStore, log *slog.Logger, now func() time.Time, replaySafe []string, meter metric.Meter) *DeadLetterWriter {
	if pool == nil || log == nil || now == nil || meter == nil {
		panic("messaging: NewDeadLetterWriter requires pool, log, now, meter")
	}
	counter, err := meter.Int64Counter(DeadLetteredCounterName,
		metric.WithDescription("Poisoned messages persisted to common.dead_letter, by handler, topic and replay_safe; replay_safe=false waits for a person."))
	if err != nil {
		// The SDK hands back a usable instrument beside a name error, and the name is a constant.
		log.Error("dead-letter counter unavailable", "err", err)
	}
	safe := make(map[string]bool, len(replaySafe))
	for _, h := range replaySafe {
		safe[h] = true
	}
	return &DeadLetterWriter{pool: pool, log: log, now: now, replaySafe: safe, counter: counter}
}

// persist writes one dead_letter row from a poisoned message. The
// PoisonQueue middleware stamps the poison metadata keys
// (wmw.ReasonForPoisonedKey / PoisonedTopicKey / PoisonedHandlerKey).
// Always returns nil — best-effort, ack-on-write-failure (see type doc).
func (w *DeadLetterWriter) persist(ctx context.Context, msg *message.Message) error {
	handler := msg.Metadata.Get(wmw.PoisonedHandlerKey)
	topic := msg.Metadata.Get(wmw.PoisonedTopicKey)
	// Counted before the insert, so a dead letter whose row could not be written still pages.
	w.counter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("handler", handler),
		attribute.String("topic", topic),
		attribute.Bool("replay_safe", w.replaySafe[handler]),
	))

	metaJSON, err := json.Marshal(map[string]string(msg.Metadata))
	if err != nil {
		// Metadata is a string map; marshal cannot realistically fail.
		// If it does, fall back to an empty object so the row still lands.
		metaJSON = []byte("{}")
	}

	_, err = w.pool.Exec(ctx, `
		INSERT INTO common.dead_letter
			(id, topic, handler_name, message_id, reason, payload, metadata, dead_lettered_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`,
		ids.NewV7(),
		topic,
		handler,
		msg.UUID,
		msg.Metadata.Get(wmw.ReasonForPoisonedKey),
		msg.Payload,
		metaJSON,
		w.now().UTC(),
	)
	if err != nil {
		// Best-effort: log + ack. A poison record is forensic, not
		// load-bearing; never wedge the consumer on it.
		w.log.ErrorContext(ctx, "dead-letter persist failed",
			"message_id", msg.UUID,
			"poisoned_handler", handler,
			"err", err)
	}
	return nil
}
