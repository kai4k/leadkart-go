// Package audit holds the cross-cutting audit-log writer that persists
// to `common.audit_log_entry` per messaging.md "Audit log
// middleware — commands only" + data-retention.md "Audit log retention".
//
// The writer is consumed by both the Watermill router's
// AuditLoggingMiddleware (auto-write per processed message) and the
// HTTP idempotency middleware (audit replay-attempts). Both call sites
// produce one row per command; queries filter by action + user_id +
// tenant_id + occurred_at_utc.
//
// Per audit-checklist.md §12: failure to write the audit row MUST
// NOT cascade — audit-log outage is logged at WARN and swallowed.
// Otherwise a Postgres blip would 500 every command.
package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

// Entry is the row shape of common.audit_log_entry — used by
// both [Writer.Write] (caller leaves ID zero; writer generates) and
// [Reader] (read-back populates ID from the row).
//
// UserID / TenantID / CorrelationID use uuid.Nil for "absent" (NULL
// in the column) — keeps the API signature simple without sprinkling
// pointers everywhere. The writer translates Nil → SQL NULL.
//
// ActOperatorID / ActSessionID / ActReason are the RFC 8693 actor-
// chain columns (per ADR 0045 + migration 20260524000001). Populated
// ONLY for rows emitted under a scoped impersonation token; nil/zero
// for regular rows. Translates to SQL NULL the same way.
type Entry struct {
	ID            uuid.UUID // populated on read; WriteStrict mints a v7, WriteStrictMany keeps a caller's (else mints)
	Action        string
	UserID        uuid.UUID
	TenantID      uuid.UUID
	CorrelationID uuid.UUID
	OccurredAtUTC time.Time
	Duration      time.Duration
	Succeeded     bool
	FailureReason string
	Payload       Payload // what is written; the zero value is SQL NULL
	Stored        []byte  // the row's jsonb as read back; the writer ignores it

	// Impersonation actor chain (RFC 8693 act claim) — populated by
	// AuditLoggingMiddleware when the request's JWT carries Claims.Act.
	ActOperatorID uuid.UUID // uuid.Nil for non-impersonation rows
	ActSessionID  uuid.UUID // uuid.Nil for non-impersonation rows
	ActReason     string    // empty for non-impersonation rows
}

// Writer persists [Entry] rows. Concrete implementation; constructed
// once at composition root + injected wherever audit writes happen.
type Writer struct {
	pool *pgxpool.Pool
	log  *slog.Logger
	now  func() time.Time
}

// NewWriter wires the writer. `now` is the explicit time source per
// the clock-injection refactor — composition root wires `time.Now`.
// A nil clock panics (a wiring bug).
func NewWriter(pool *pgxpool.Pool, log *slog.Logger, now func() time.Time) *Writer {
	if log == nil {
		panic("audit: NewWriter log required")
	}
	if now == nil {
		panic("audit: NewWriter clock required")
	}
	return &Writer{pool: pool, log: log, now: now}
}

// Write inserts an audit row. Returns nil on success.
//
// Per audit-checklist.md §12 — Write failures NEVER cascade out of the
// caller. The writer logs at WARN + returns nil so an audit-log outage
// doesn't 500 every authenticated request. Caller can ignore the
// return; it exists for tests + observability.
func (w *Writer) Write(ctx context.Context, e Entry) error {
	if err := w.WriteStrict(ctx, e); err != nil {
		if errors.Is(err, errInvalidEntry) {
			return err
		}
		// Audit-log outage MUST NOT cascade. Log + swallow per audit-checklist.md §12. Returning
		// the error here would 500 every authenticated request the moment the audit table /
		// Postgres has a transient blip, which is the exact failure mode the doctrine forbids.
		w.log.WarnContext(ctx, "audit: write failed (swallowed)",
			"action", e.Action, "err", err)
	}
	return nil
}

var errInvalidEntry = errors.New("audit: invalid entry")

// WriteStrict is [Writer.Write] that returns the database error instead of logging and swallowing
// it. For a caller that owns the failure policy (the platform-access trail logs it at ERROR and
// counts it, ADR 0076 P4); every other caller uses Write.
func (w *Writer) WriteStrict(ctx context.Context, e Entry) error {
	if e.OccurredAtUTC.IsZero() {
		e.OccurredAtUTC = w.now()
	}
	return Insert(e, func(query string, args ...any) error {
		_, err := w.pool.Exec(ctx, query, args...)
		return err
	})
}

// Insert writes e as one row through exec, the Exec of a pgx or database/sql transaction. An operator
// command writes its row in its own transaction with it, so every row's payload is a declared record.
func Insert(e Entry, exec func(query string, args ...any) error) error {
	if e.Action == "" {
		return fmt.Errorf("%w: Entry.Action required", errInvalidEntry)
	}
	if e.OccurredAtUTC.IsZero() {
		return fmt.Errorf("%w: Entry.OccurredAtUTC required", errInvalidEntry)
	}

	var (
		userIDArg        any = nil
		tenantIDArg      any = nil
		correlationIDArg any = nil
		failureReasonArg any = nil
		payloadArg       any = nil
		actOperatorIDArg any = nil
		actSessionIDArg  any = nil
		actReasonArg     any = nil
	)
	if e.UserID != uuid.Nil {
		userIDArg = e.UserID
	}
	if e.TenantID != uuid.Nil {
		tenantIDArg = e.TenantID
	}
	if e.CorrelationID != uuid.Nil {
		correlationIDArg = e.CorrelationID
	}
	if e.FailureReason != "" {
		failureReasonArg = e.FailureReason
	}
	if p := e.Payload.JSON(); p != nil {
		payloadArg = p
	}
	if e.ActOperatorID != uuid.Nil {
		actOperatorIDArg = e.ActOperatorID
	}
	if e.ActSessionID != uuid.Nil {
		actSessionIDArg = e.ActSessionID
	}
	if e.ActReason != "" {
		actReasonArg = e.ActReason
	}

	return exec(`
		INSERT INTO common.audit_log_entry
			(id, action, user_id, tenant_id, correlation_id,
			 occurred_at_utc, duration_ms, succeeded, failure_reason, payload,
			 act_operator_id, act_session_id, act_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`,
		ids.NewV7(),
		e.Action,
		userIDArg,
		tenantIDArg,
		correlationIDArg,
		e.OccurredAtUTC.UTC(),
		e.Duration.Milliseconds(),
		e.Succeeded,
		failureReasonArg,
		payloadArg,
		actOperatorIDArg,
		actSessionIDArg,
		actReasonArg,
	)
}

// WriteStrictMany is [Writer.WriteStrict] for several rows in ONE statement: all of them are written,
// or none and the error. For a caller that owns the failure policy and must not pay one round trip a
// row (the edge write audit's summary rows, review AUD N2-3). No rows is no statement.
//
// A row with an ID keeps it, and a row whose ID is already written is skipped (ON CONFLICT DO NOTHING):
// a caller that names its rows may send a batch again after an error that hid a commit, and nothing is
// written twice (review AUD N3-1). A row without an ID gets a fresh v7.
func (w *Writer) WriteStrictMany(ctx context.Context, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	n := len(entries)
	var (
		rowIDs     = make([]string, n)
		actions    = make([]string, n)
		users      = make([]*string, n)
		tenants    = make([]*string, n)
		corrs      = make([]*string, n)
		occurred   = make([]time.Time, n)
		durations  = make([]int64, n)
		succeeded  = make([]bool, n)
		failures   = make([]*string, n)
		payloads   = make([]*string, n)
		operators  = make([]*string, n)
		sessions   = make([]*string, n)
		actReasons = make([]*string, n)
	)
	for i, e := range entries {
		if e.Action == "" {
			return fmt.Errorf("%w: Entry.Action required", errInvalidEntry)
		}
		if e.OccurredAtUTC.IsZero() {
			e.OccurredAtUTC = w.now()
		}
		rowIDs[i], actions[i], occurred[i] = ids.NewV7().String(), e.Action, e.OccurredAtUTC.UTC()
		if e.ID != uuid.Nil {
			rowIDs[i] = e.ID.String()
		}
		durations[i], succeeded[i] = e.Duration.Milliseconds(), e.Succeeded
		users[i], tenants[i], corrs[i] = uuidText(e.UserID), uuidText(e.TenantID), uuidText(e.CorrelationID)
		operators[i], sessions[i] = uuidText(e.ActOperatorID), uuidText(e.ActSessionID)
		failures[i], actReasons[i] = nonEmpty(e.FailureReason), nonEmpty(e.ActReason)
		payloads[i] = nonEmpty(e.Payload.String())
	}
	_, err := w.pool.Exec(ctx, `
		INSERT INTO common.audit_log_entry
			(id, action, user_id, tenant_id, correlation_id,
			 occurred_at_utc, duration_ms, succeeded, failure_reason, payload,
			 act_operator_id, act_session_id, act_reason)
		SELECT * FROM unnest(
			$1::text[]::uuid[], $2::text[], $3::text[]::uuid[], $4::text[]::uuid[], $5::text[]::uuid[],
			$6::timestamptz[], $7::bigint[], $8::boolean[], $9::text[], $10::text[]::jsonb[],
			$11::text[]::uuid[], $12::text[]::uuid[], $13::text[])
		ON CONFLICT (id) DO NOTHING
	`, rowIDs, actions, users, tenants, corrs, occurred, durations, succeeded, failures, payloads, operators, sessions, actReasons)
	return err
}

// uuidText is id as text, or nil (SQL NULL) for uuid.Nil.
func uuidText(id uuid.UUID) *string {
	if id == uuid.Nil {
		return nil
	}
	s := id.String()
	return &s
}

// nonEmpty is s, or nil (SQL NULL) for "".
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
