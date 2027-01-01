package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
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

// DeadLetteredCounterName is the counter of poisoned messages, one per persist attempt (the metric ADR 0071
// promised): attributes handler, topic, replay_safe and replayable (replay_safe AND the handler timed
// out: what the replay job delivers again; review ops I-1). An increment with replayable=false is a dead
// letter the replay job never delivers, so it waits for a person (docs/runbooks/dead-letters.md):
// the DeadLetterNeedsPerson alert pages on it.
const DeadLetteredCounterName = "leadkart.messaging.dead_lettered"

// deadLetterMeterName names the meter of the dead-letter instruments.
const deadLetterMeterName = "leadkart/messaging/dead_letters"

// DeadLetterReplaysExhaustedCounterName counts the replay job giving up (review ops I-2): a replayable
// dead letter whose (message, handler) pair already had [MaxDeadLetterReplays] replays, so no replay
// will come. Attribute handler. The alert: increase(leadkart_messaging_dead_letter_replays_exhausted_total[1h]) > 0.
const DeadLetterReplaysExhaustedCounterName = "leadkart.messaging.dead_letter_replays_exhausted"

// deadLetterStore is what the writer needs of the database: the insert and a pair's replay count.
type deadLetterStore interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	ReplaysOf(ctx context.Context, messageID, handler string) (int, error)
}

// DeadLetterWriter persists poisoned messages (salvaged to
// [DeadLetterTopic] by the PoisonQueue middleware) into
// common.dead_letter for inspection and replay, and counts each one on
// [DeadLetteredCounterName].
//
// Mirrors [audit.Writer]: raw pgx against a common table (no common sqlc
// target yet). The row is the only copy of a poisoned message, so a failed
// write is returned: the router retries it with backoff and does not ack
// until the row is written.
type DeadLetterWriter struct {
	pool       deadLetterStore
	log        *slog.Logger
	now        func() time.Time
	replaySafe map[string]bool
	counter    metric.Int64Counter
	exhausted  metric.Int64Counter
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
	return newDeadLetterWriter(pgDeadLetterStore{pool}, log, now, replaySafe, otel.Meter(deadLetterMeterName))
}

func newDeadLetterWriter(pool deadLetterStore, log *slog.Logger, now func() time.Time, replaySafe []string, meter metric.Meter) *DeadLetterWriter {
	if pool == nil || log == nil || now == nil || meter == nil {
		panic("messaging: NewDeadLetterWriter requires pool, log, now, meter")
	}
	counter, err := meter.Int64Counter(DeadLetteredCounterName,
		metric.WithDescription("Attempts to persist a poisoned message to common.dead_letter, by handler, topic, replay_safe and replayable; replayable=false waits for a person."))
	if err != nil {
		// The SDK hands back a usable instrument beside a name error, and the name is a constant.
		log.Error("dead-letter counter unavailable", "err", err)
	}
	safe := make(map[string]bool, len(replaySafe))
	for _, h := range replaySafe {
		safe[h] = true
	}
	exhausted, err := meter.Int64Counter(DeadLetterReplaysExhaustedCounterName,
		metric.WithDescription("Replayable dead letters whose replays ran out: no replay will come, a person must act."))
	if err != nil {
		log.Error("dead-letter exhausted counter unavailable", "err", err)
	}
	return &DeadLetterWriter{pool: pool, log: log, now: now, replaySafe: safe, counter: counter, exhausted: exhausted}
}

// persist writes one dead_letter row from a poisoned message. The
// PoisonQueue middleware stamps the poison metadata keys
// (wmw.ReasonForPoisonedKey / PoisonedTopicKey / PoisonedHandlerKey).
// A failed insert is returned so the message is not acked (see type doc).
func (w *DeadLetterWriter) persist(ctx context.Context, msg *message.Message) error {
	handler := msg.Metadata.Get(wmw.PoisonedHandlerKey)
	topic := msg.Metadata.Get(wmw.PoisonedTopicKey)
	replayable := w.replaySafe[handler] && strings.HasPrefix(msg.Metadata.Get(wmw.ReasonForPoisonedKey), TimeoutReasonPrefix)
	// Counted before the insert, so a dead letter whose row could not be written still pages.
	w.counter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("handler", handler),
		attribute.String("topic", topic),
		attribute.Bool("replay_safe", w.replaySafe[handler]),
		attribute.Bool("replayable", replayable),
	))

	meta := make(map[string]string, len(msg.Metadata))
	for k, v := range msg.Metadata {
		meta[k] = storableText(v)
	}
	metaJSON, err := json.Marshal(meta)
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
		storableText(msg.Metadata.Get(wmw.ReasonForPoisonedKey)),
		msg.Payload,
		metaJSON,
		w.now().UTC(),
	)
	if err != nil {
		w.log.ErrorContext(ctx, "dead-letter persist failed",
			"message_id", msg.UUID,
			"poisoned_handler", handler,
			"err", err)
		return fmt.Errorf("messaging: persist dead letter %s of %s: %w", msg.UUID, handler, err)
	}
	if replayable {
		w.countExhausted(ctx, msg.UUID, handler)
	}
	return nil
}

// storableText drops what Postgres refuses in text and jsonb (invalid UTF-8, NUL): an error message
// can carry either, and that insert would then fail on every retry.
func storableText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// countExhausted counts the replay job giving up on a replayable dead letter: its (message, handler)
// pair already had every replay. A count that cannot be read is logged, never retried.
func (w *DeadLetterWriter) countExhausted(ctx context.Context, messageID, handler string) {
	n, err := w.pool.ReplaysOf(ctx, messageID, handler)
	if err != nil {
		w.log.WarnContext(ctx, "dead-letter replay count unavailable", "message_id", messageID, "handler", handler, "err", err)
		return
	}
	if n >= MaxDeadLetterReplays {
		w.exhausted.Add(ctx, 1, metric.WithAttributes(attribute.String("handler", handler)))
	}
}

// pgDeadLetterStore is the pool behind [DeadLetterWriter].
type pgDeadLetterStore struct{ pool *pgxpool.Pool }

func (s pgDeadLetterStore) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return s.pool.Exec(ctx, sql, args...)
}

// ReplaysOf is how many replays the (message, handler) pair had (the replay table's pair index).
func (s pgDeadLetterStore) ReplaysOf(ctx context.Context, messageID, handler string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM common.dead_letter_replay WHERE message_id = $1 AND handler_name = $2`,
		messageID, handler).Scan(&n)
	return n, err
}
