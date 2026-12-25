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
	// ListByTenant returns up to limit entries scoped to tenantID that match f,
	// strictly older than (before, beforeID) in keyset tuple order. The platform-
	// access rows are never part of the company's feed (ADR 0076 P5). The read walks
	// under the list scan budget: a non-nil Position says it stopped before the feed's
	// end, and the next read resumes after it.
	ListByTenant(ctx context.Context, tenantID uuid.UUID, f TenantFilter, before time.Time, beforeID uuid.UUID, limit int32) ([]Entry, *Position, error)

	// ListByUser returns up to limit entries scoped to userID,
	// strictly older than (before, beforeID) in keyset tuple order.
	ListByUser(ctx context.Context, userID uuid.UUID, before time.Time, beforeID uuid.UUID, limit int32) ([]Entry, error)

	// ListPlatformAccess returns up to limit platform-access entries (the actions of
	// [IsPlatformAccessAction]) matching f, strictly older than (before, beforeID) in
	// keyset tuple order. ADR 0076 P5: read through a platform route gated by
	// platform.audit.view; the company's own feed never carries these rows.
	ListPlatformAccess(ctx context.Context, f AccessFilter, before time.Time, beforeID uuid.UUID, limit int32) ([]Entry, error)
}

// The two actions of the platform-access trail (ADR 0076 P4): one row per request a platform
// operator ran in a foreign company through the operator scope (the X-Tenant-Id or the path door). A
// write's row is its one edge write row (ADR 0087).
const (
	ActionPlatformScopeRead  = "platform.scope.read"
	ActionPlatformScopeWrite = "platform.scope.write"
)

// ActionAPIWrite is the edge row of every other write the API answered (ADR 0087): one row per request
// with a method other than GET or HEAD that a route answered, success or refusal. An operator's write
// into a foreign company is the same one row, written as [ActionPlatformScopeWrite].
const ActionAPIWrite = "api.write"

// ActionAPIExport is the edge row of every request to an export route (ADR 0092), success, refusal or
// a file cut short, an operator's attempt included: a read that carries records away.
const ActionAPIExport = "api.export"

// ActionBootstrapSuperAdminCreated is the row cmd/bootstrap writes, in the transaction that creates it,
// when it creates the platform Super Admin (review AUD M-8, ADR 0087): the one authority write that
// does not pass through the API. No actor (a deploy runs it); the platform company; the new person,
// membership and role ids.
const ActionBootstrapSuperAdminCreated = "bootstrap.super_admin_created"

// IsPlatformAccessAction reports whether action is a platform-access row.
func IsPlatformAccessAction(action string) bool {
	return action == ActionPlatformScopeRead || action == ActionPlatformScopeWrite
}

// TenantFilter narrows a company's activity feed (ADR 0076 A3). A zero field does not filter.
type TenantFilter struct {
	// ActorMembershipID keeps what one member of the company did, active or not: the row's acting
	// person is resolved through that membership in the same company. A membership that is not
	// the company's matches nothing.
	ActorMembershipID uuid.UUID
	From              time.Time // inclusive
	To                time.Time // exclusive
	// Modules keeps the rows of these modules ([Modules]).
	Modules []string
	// RecordIDs keeps the rows whose request named one of these records, at most [MaxRecordIDs].
	RecordIDs []uuid.UUID
}

// Position is a place in the feed's keyset order.
type Position struct {
	At time.Time
	ID uuid.UUID
}

// MaxRecordIDs is the most records one read of the feed filters by.
const MaxRecordIDs = 20

// Modules is the closed set a row's module belongs to (the generated column common.audit_log_entry.module).
var Modules = []string{"analytics", "companysettings", "crm", "dispatch", "documents", "exports", "identity", "imports", "inventory", "notifications", "orders", "people", "platform", "purchase", "tasks"}

// AccessFilter narrows the platform-access trail. A zero field does not filter.
type AccessFilter struct {
	OperatorID uuid.UUID // the operator's person id
	TenantID   uuid.UUID // the company entered
	From       time.Time // inclusive
	To         time.Time // exclusive
}

// ActionMfaFactorResealed is the row cmd/mfa-keys writes, in the transaction that moves one factor's
// secret to the front MFA key (review sec1 I2): an operator command outside the API. The factor and
// its person, the key it left and the key it moved to, and the operator's reason; never the secret.
const ActionMfaFactorResealed = "mfa_keys.factor_resealed"

// ActionMfaServerReset is the row cmd/mfa-reset writes, in the transaction that resets one person's second
// factor (production lane B round 5): an operator command outside the API, so no actor. The person, the
// factor and the operator's reason; never the email or a secret.
const ActionMfaServerReset = "mfa_reset.factor_reset"
