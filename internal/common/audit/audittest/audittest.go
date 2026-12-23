// Package audittest holds typed read-side helpers for integration
// tests that need to assert on the common.audit_log_entry
// state — without each test re-deriving the same raw SQL.
//
// Why this package exists: per ADR 0004, all production DB access
// goes through sqlc. Test files were historically exempt from that
// rule (the arch-test sqlc gates scope to non-test files), so each
// integration test that wanted to verify "did the subscriber write
// the audit row?" rolled its own raw `SELECT count(*) FROM
// common.audit_log_entry WHERE action = ...` query.
//
// That blanket exemption was the structural gap that let the
// // arch-test:ignore-err annotation get injected inside a SQL
// string literal (the multi-line backtick made the annotation look
// like a normal trailing comment to a mechanical sweep tool). Typed
// helpers make the bug class impossible — there's no multi-line raw
// string to corrupt.
//
// Tests in non-audit packages MUST use this helper for audit reads.
// The companion arch test TestArch_NoRawSQLInTests enforces it.
package audittest

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// CountByAction returns the number of audit_log_entry rows matching
// the supplied action with succeeded=true. Used to assert that a
// subscriber / audit middleware wrote the expected event.
//
// Failure (query error) calls t.Fatalf — callers should treat the
// returned count as authoritative.
func CountByAction(t testing.TB, pool *pgxpool.Pool, action string) int64 {
	t.Helper()
	n, err := tsdb.New(pool).CountSucceededAuditByAction(t.Context(), action)
	if err != nil {
		t.Fatalf("audittest.CountByAction(%q): %v", action, err)
	}
	return n
}

// CountAnyOutcomeByAction is [CountByAction] without the succeeded filter.
func CountAnyOutcomeByAction(t testing.TB, pool *pgxpool.Pool, action string) int64 {
	t.Helper()
	n, err := tsdb.New(pool).CountAuditByAction(t.Context(), action)
	if err != nil {
		t.Fatalf("audittest.CountAnyOutcomeByAction(%q): %v", action, err)
	}
	return n
}

// CountFailedByAction counts the rows of action that record a failure.
func CountFailedByAction(t testing.TB, pool *pgxpool.Pool, action string) int64 {
	t.Helper()
	n, err := tsdb.New(pool).CountFailedAuditByAction(t.Context(), action)
	if err != nil {
		t.Fatalf("audittest.CountFailedByAction(%q): %v", action, err)
	}
	return n
}

// CountActorlessByExactPayload counts the succeeded rows of action that have no actor and whose payload equals
// payload exactly (jsonb equality: key order is irrelevant).
func CountActorlessByExactPayload(t testing.TB, pool *pgxpool.Pool, action string, payload map[string]string) int64 {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("audittest.CountActorlessByExactPayload: marshal: %v", err)
	}
	n, err := tsdb.New(pool).CountActorlessSucceededAuditByExactPayload(t.Context(),
		tsdb.CountActorlessSucceededAuditByExactPayloadParams{Action: action, Payload: raw})
	if err != nil {
		t.Fatalf("audittest.CountActorlessByExactPayload(%q, %v): %v", action, payload, err)
	}
	return n
}

// Act is the delegated-act trio of an audit row; a nil field is a NULL column.
type Act struct {
	OperatorID *uuid.UUID
	SessionID  *uuid.UUID
	Reason     *string
}

// ActByAction returns the act columns of the one audit row written for action.
func ActByAction(t testing.TB, pool *pgxpool.Pool, action string) Act {
	t.Helper()
	r, err := tsdb.New(pool).AuditActFieldsByAction(t.Context(), action)
	if err != nil {
		t.Fatalf("audittest.ActByAction(%q): %v", action, err)
	}
	return Act{OperatorID: r.ActOperatorID, SessionID: r.ActSessionID, Reason: r.ActReason}
}

// CountByActionPayload returns the number of audit_log_entry rows for action
// whose jsonb payload carries every supplied key with the supplied value — for
// a command that writes one row per thing it moved, and whose rows are told
// apart only by what the payload records. Unlike [CountByAction] it does not
// filter on succeeded: the caller asks about a payload shape, not an outcome.
//
// Failure (query error) calls t.Fatalf — callers should treat the returned
// count as authoritative.
func CountByActionPayload(t testing.TB, pool *pgxpool.Pool, action string, payload map[string]string) int64 {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("audittest.CountByActionPayload: marshal: %v", err)
	}
	n, err := tsdb.New(pool).CountAuditByActionPayload(t.Context(), tsdb.CountAuditByActionPayloadParams{Action: action, Payload: raw})
	if err != nil {
		t.Fatalf("audittest.CountByActionPayload(%q, %v): %v", action, payload, err)
	}
	return n
}

// HasAtLeastOneByAction is the canonical wait-until predicate for
// subscriber-commit assertions. Wraps CountByAction in a polling
// shape — returns true once at least one matching row exists.
//
// Designed to be passed to waitFor / similar polling helpers.
func HasAtLeastOneByAction(t testing.TB, pool *pgxpool.Pool, action string) func() bool {
	return func() bool {
		return CountByAction(t, pool, action) >= 1
	}
}

// Row is the part of an audit row the actor and failure assertions read.
type Row struct {
	UserID        *uuid.UUID // nil when the row has no actor
	Succeeded     bool
	FailureReason *string // nil when the row records no failure
	Payload       []byte  // the jsonb payload; nil when the row has none
}

// RowByAction returns the first audit row for action, and false when none is
// written yet (the caller polls).
func RowByAction(t testing.TB, pool *pgxpool.Pool, action string) (Row, bool) {
	t.Helper()
	r, err := tsdb.New(pool).FirstAuditRowByAction(t.Context(), action)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, false
	}
	if err != nil {
		t.Fatalf("audittest.RowByAction(%q): %v", action, err)
	}
	return Row{UserID: r.UserID, Succeeded: r.Succeeded, FailureReason: r.FailureReason, Payload: r.Payload}, true
}
