//go:build integration

package messagingtest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// OutboxRow is one unwrapped outbox entry: the destination module topic
// the Forwarder would republish to, plus the inner Watermill message
// (payload + metadata) the subscriber would receive.
type OutboxRow struct {
	DestinationTopic string
	Message          *message.Message
}

// envelope mirrors the watermill forwarder's wire envelope (an unexported
// type in components/forwarder, so the JSON shape is re-declared here —
// keep in lockstep with components/forwarder/envelope.go).
type envelope struct {
	DestinationTopic string            `json:"destination_topic"`
	UUID             string            `json:"uuid"`
	Payload          []byte            `json:"payload"`
	Metadata         map[string]string `json:"metadata"`
}

// DrainOutbox reads every row currently in common.outbox (oldest first by
// "offset"), unwraps each forwarder envelope, and returns them. Read-only
// — it does NOT delete rows, so callers may assert repeatedly. Ordering
// matches the Forwarder's drain order ("offset" ASC).
//
// Use after driving production code that writes to the outbox (a repository
// Add/UpdateByID, or a handler's EnqueueInTx) to assert the
// transactional-outbox contract.
func DrainOutbox(ctx context.Context, t *testing.T, pool *pgxpool.Pool) []OutboxRow {
	t.Helper()

	payloads, err := tsdb.New(pool).ListOutboxPayloads(ctx)
	if err != nil {
		t.Fatalf("messagingtest: query %s: %v", messaging.OutboxTable, err)
	}

	var out []OutboxRow
	for _, raw := range payloads {
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("messagingtest: unmarshal envelope: %v", err)
		}
		msg := message.NewMessage(env.UUID, env.Payload)
		msg.Metadata = env.Metadata
		out = append(out, OutboxRow{DestinationTopic: env.DestinationTopic, Message: msg})
	}
	return out
}

// RowsForTopic returns only the rows whose destination topic matches —
// the canonical way to assert on THIS module's event after ADR 0064, since
// the shared common.outbox relay also carries events from cross-module
// test seeds (e.g. an inventory test that seeds a tenant emits an identity
// event into the same relay). Filter to your module's topic, then count.
func RowsForTopic(rows []OutboxRow, topic string) []OutboxRow {
	out := make([]OutboxRow, 0, len(rows))
	for _, r := range rows {
		if r.DestinationTopic == topic {
			out = append(out, r)
		}
	}
	return out
}

// EventTypes returns the event_type metadata header of each row, in drain
// order — the common assertion for "which events did the producer emit".
func EventTypes(rows []OutboxRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Message.Metadata.Get(messaging.HeaderEventType)
	}
	return out
}

// DeadLetterCount returns how many common.dead_letter rows the named handler
// has (a poisoned message is salvaged there after its retries are spent).
func DeadLetterCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string) int {
	t.Helper()
	n, err := tsdb.New(pool).CountDeadLettersByHandler(ctx, handlerName)
	if err != nil {
		t.Fatalf("messagingtest: count dead letters: %v", err)
	}
	return int(n)
}

// ReplayCount returns how many replays of the named handler's dead letters are
// recorded in common.dead_letter_replay.
func ReplayCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string) int {
	t.Helper()
	n, err := tsdb.New(pool).CountReplaysByHandler(ctx, handlerName)
	if err != nil {
		t.Fatalf("messagingtest: count replays: %v", err)
	}
	return int(n)
}

// DeadLetterMessageIDs returns the distinct original message ids the named handler
// dead-lettered.
func DeadLetterMessageIDs(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string) []string {
	t.Helper()
	ids, err := tsdb.New(pool).ListDeadLetterMessageIDsByHandler(ctx, handlerName)
	if err != nil {
		t.Fatalf("messagingtest: read dead letters: %v", err)
	}
	return ids
}

// DeadLetterHandlersOf returns the handlers that dead-lettered the message with the given id (its
// handler failed every attempt, or ran past its attempt timeout on each), in name order. A test that
// waits for a message to be handled reads it to tell "handled and failed" from a wrong outcome.
func DeadLetterHandlersOf(ctx context.Context, t *testing.T, pool *pgxpool.Pool, messageID string) []string {
	t.Helper()
	hs, err := tsdb.New(pool).ListDeadLetterHandlersByMessage(ctx, messageID)
	if err != nil {
		t.Fatalf("messagingtest: read dead letters: %v", err)
	}
	return hs
}

// DeadLetterReasonOf returns the reason and handler of the dead letter written for messageID, and false when none
// is written yet (the caller polls).
func DeadLetterReasonOf(ctx context.Context, t testing.TB, pool *pgxpool.Pool, messageID string) (reason, handler string, ok bool) {
	t.Helper()
	r, err := tsdb.New(pool).GetDeadLetterByMessage(ctx, messageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		t.Fatalf("messagingtest: read dead letter of %s: %v", messageID, err)
	}
	return r.Reason, r.HandlerName, true
}

// SeedDeadLetter writes one dead letter of the named handler at the given time and returns its id: a gate
// over the dead-letter reads needs rows at chosen ages, which the writer (stamped with its clock at
// persist) does not give.
func SeedDeadLetter(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string, at time.Time) uuid.UUID {
	t.Helper()
	return SeedDeadLetterWith(ctx, t, pool, "seeded.events", handlerName, uuid.NewString(), "seeded", at)
}

// SeedDeadLetterWith is [SeedDeadLetter] with the topic, message id and reason chosen too.
func SeedDeadLetterWith(ctx context.Context, t *testing.T, pool *pgxpool.Pool, topic, handlerName, messageID, reason string, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	err := tsdb.New(pool).InsertDeadLetter(ctx, tsdb.InsertDeadLetterParams{
		ID: id, Topic: topic, HandlerName: handlerName, MessageID: messageID, Reason: reason,
		Payload: []byte("{}"), Metadata: []byte("{}"), DeadLetteredAt: pgtype.Timestamptz{Time: at, Valid: true},
	})
	if err != nil {
		t.Fatalf("messagingtest: seed dead letter: %v", err)
	}
	return id
}

// SeedReplay records one replay of the dead letter deadLetterID (as the replay job does) at the given time.
func SeedReplay(ctx context.Context, t *testing.T, pool *pgxpool.Pool, deadLetterID uuid.UUID, handlerName string, at time.Time) {
	t.Helper()
	err := tsdb.New(pool).InsertDeadLetterReplay(ctx, tsdb.InsertDeadLetterReplayParams{
		ID: uuid.New(), DeadLetterID: deadLetterID, MessageID: "seeded", HandlerName: handlerName,
		ReplayedAt: pgtype.Timestamptz{Time: at, Valid: true},
	})
	if err != nil {
		t.Fatalf("messagingtest: seed replay: %v", err)
	}
}
