//go:build integration

// arch-test:raw-sql-reason — reads and plants rows on the outbox, dead-letter and replay tables: those tables ARE the subject.
//   Only the table name is interpolated, from the one constant that names it.

// Package messagingtest provides integration-test helpers for asserting
// on the transactional outbox without driving the production Watermill
// Forwarder (which is library code, tested by watermill-sql itself).
//
// The canonical assertion after ADR 0064: the producer wrote an enveloped
// row to common.outbox in the same tx as the aggregate write. DrainOutbox
// reads those rows + unwraps the forwarder envelope so tests can assert on
// the destination topic, event_type / tenant metadata, and payload that
// the forwarder will republish — the observable contract, minus the broker
// hop.
package messagingtest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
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

	//nolint:gosec // test helper; table name is a package constant, not user input.
	q := fmt.Sprintf(`SELECT payload FROM %s ORDER BY "offset" ASC`, messaging.OutboxTable)
	rows, err := pool.Query(ctx, q)
	if err != nil {
		t.Fatalf("messagingtest: query %s: %v", messaging.OutboxTable, err)
	}
	defer rows.Close()

	var out []OutboxRow
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("messagingtest: scan outbox row: %v", err)
		}
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("messagingtest: unmarshal envelope: %v", err)
		}
		msg := message.NewMessage(env.UUID, env.Payload)
		msg.Metadata = env.Metadata
		out = append(out, OutboxRow{DestinationTopic: env.DestinationTopic, Message: msg})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("messagingtest: iterate outbox rows: %v", err)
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
	var n int
	const q = `
		SELECT count(*) FROM common.dead_letter WHERE handler_name = $1
	`
	if err := pool.QueryRow(ctx, q, handlerName).Scan(&n); err != nil {
		t.Fatalf("messagingtest: count dead letters: %v", err)
	}
	return n
}

// ReplayCount returns how many replays of the named handler's dead letters are
// recorded in common.dead_letter_replay.
func ReplayCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM common.dead_letter_replay WHERE handler_name = $1`, handlerName).Scan(&n); err != nil {
		t.Fatalf("messagingtest: count replays: %v", err)
	}
	return n
}

// DeadLetterMessageIDs returns the distinct original message ids the named handler
// dead-lettered.
func DeadLetterMessageIDs(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string) []string {
	t.Helper()
	return deadLetterColumn(ctx, t, pool, `SELECT DISTINCT message_id FROM common.dead_letter WHERE handler_name = $1 ORDER BY message_id`, handlerName)
}

// DeadLetterHandlersOf returns the handlers that dead-lettered the message with the given id (its
// handler failed every attempt, or ran past its attempt timeout on each), in name order. A test that
// waits for a message to be handled reads it to tell "handled and failed" from a wrong outcome.
func DeadLetterHandlersOf(ctx context.Context, t *testing.T, pool *pgxpool.Pool, messageID string) []string {
	t.Helper()
	return deadLetterColumn(ctx, t, pool, `SELECT DISTINCT handler_name FROM common.dead_letter WHERE message_id = $1 ORDER BY handler_name`, messageID)
}

// deadLetterColumn runs a one-column, one-argument read of common.dead_letter.
func deadLetterColumn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, q, arg string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, q, arg)
	if err != nil {
		t.Fatalf("messagingtest: read dead letters: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("messagingtest: scan dead letter: %v", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("messagingtest: read dead letters: %v", err)
	}
	return out
}

// SeedDeadLetter writes one dead letter of the named handler at the given time and returns its id: a gate
// over the dead-letter reads needs rows at chosen ages, which the writer (stamped with its clock at
// persist) does not give.
func SeedDeadLetter(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handlerName string, at time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO common.dead_letter (id, topic, handler_name, message_id, reason, payload, metadata, dead_lettered_at)
		VALUES ($1, 'seeded.events', $2, $3, 'seeded', '\x7b7d', '{}', $4)`, id, handlerName, uuid.NewString(), at); err != nil {
		t.Fatalf("messagingtest: seed dead letter: %v", err)
	}
	return id
}

// SeedReplay records one replay of the dead letter deadLetterID (as the replay job does) at the given time.
func SeedReplay(ctx context.Context, t *testing.T, pool *pgxpool.Pool, deadLetterID uuid.UUID, handlerName string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO common.dead_letter_replay (id, dead_letter_id, message_id, handler_name, replayed_at)
		VALUES ($1, $2, 'seeded', $3, $4)`, uuid.New(), deadLetterID, handlerName, at); err != nil {
		t.Fatalf("messagingtest: seed replay: %v", err)
	}
}
