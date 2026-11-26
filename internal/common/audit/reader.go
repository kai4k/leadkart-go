package audit

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Reader returns paginated audit-log entries from
// common.audit_log_entry. Defined here (audit package) as the
// CONSUMER-OWNED interface per Cheney "accept interfaces, return
// structs"; concrete pg-backed implementation lives in
// internal/identity/adapters/ where the sqlc-generated db.* package is
// allowed. App-layer query handlers depend on this interface only —
// no pgx, no pgxpool, no sqlc.
//
// All methods MUST be safe for concurrent use by multiple goroutines.
//
// Per audit-checklist.md §12 — the audit log carries no RLS (operator-
// facing forensic table), so all reads execute under platform-scope
// tx. Authorization is the caller's responsibility (HTTP boundary
// enforces tenant-admin / platform-operator).
//
// Cursor semantics — keyset over (occurred_at_utc DESC, id DESC) per
// ADR 0038. First page sentinel: pass (pagination.FirstPageSortValue(), uuid.Max).
// Subsequent pages: pass the LAST row's (OccurredAtUTC, ID) from the
// previous page.
type Reader interface {
	// ListByTenant returns up to limit entries scoped to tenantID,
	// strictly older than (before, beforeID) in keyset tuple order.
	ListByTenant(ctx context.Context, tenantID uuid.UUID, before time.Time, beforeID uuid.UUID, limit int32) ([]Entry, error)

	// ListByUser returns up to limit entries scoped to userID,
	// strictly older than (before, beforeID) in keyset tuple order.
	ListByUser(ctx context.Context, userID uuid.UUID, before time.Time, beforeID uuid.UUID, limit int32) ([]Entry, error)
}
