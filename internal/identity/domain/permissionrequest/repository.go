package permissionrequest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PendingFilter is which Pending requests one decider may decide, in the
// store's terms. The authority policy is the rule (ADR 0069 A6,
// authority.Actor.MayDeny); the store applies the parts of it a count needs,
// so a count of the queue is the set the policy lets the caller decide and
// not every request in their scope (review FA-I4).
type PendingFilter struct {
	// ReportsTo, when non-zero, keeps only the requests of members whose
	// effective manager is that membership (a decider below the Admin tier).
	ReportsTo membership.ID
	// Excluding, when non-zero, is a requester never kept (the caller:
	// nobody decides their own request).
	Excluding membership.ID
	// RankBound keeps only the requests of members the caller outranks: whose
	// rank (the most senior level among their live roles, 99 with none) is
	// numerically above RankFloor. Unset, rank keeps everyone (an exempt
	// caller). See authority.Actor.RequesterRankFloor.
	RankBound bool
	RankFloor int
}

// OldestPending is one bounded summary of a decider's queue.
type OldestPending struct {
	// Waiting is how many requests the filter keeps, counted up to the window.
	Waiting int
	// Requests are the longest-waiting of them, oldest first, at most rows.
	Requests []*Request
}

// HandoverCountWindow is how far a hand-over counts the requests waiting on the leaving member (rows 0: the
// count only). The preview and the recorded hand-over share it, so they count the same way.
const HandoverCountWindow = 500

// Repository persists [Request] aggregates. Per Cheney "accept
// interfaces, return structs" the contract lives in the domain layer;
// the concrete pgx/sqlc adapter lives in internal/identity/adapters/.
//
// Tenant scoping (ADR 0062 — TDL canon): identity.permission_requests
// is RLS+FORCE. Every method that takes an ID without an aggregate
// ALSO takes an EXPLICIT tenantID parameter — the adapter binds the
// GUC from the parameter at tx-begin (NOT from ctx-tenancy.WithID,
// which Khorikov §11 + Cheney mark as a hidden input). RLS remains
// the security backstop; the explicit param is the API surface
// contract. Cross-tenant audit / support tooling MUST run under
// platform scope.
type Repository interface {
	// Add persists a brand-new Pending Request. The aggregate already
	// carries its TenantID — no separate param needed. Returns
	// [ErrPendingRequestExists] if the partial unique index
	// uq_permission_requests_pending refuses the INSERT (another
	// Pending row for the same (requester, permission) tuple already
	// exists). Drains domain events into the outbox same-tx per
	// ADR 0008.
	Add(ctx context.Context, r *Request) error

	// UpdateByID loads (scoped to tenantID), mutates via updateFn,
	// persists, drains events. Per TDL Sep 2024 UpdateFn pattern
	// (ADR 0004). Returns [ErrNotFound] if the row doesn't exist or
	// RLS hides it.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, updateFn func(*Request) (bool, error)) error

	// GetByID returns the Request scoped to tenantID, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Request, error)

	// GetPendingForMembership returns every Pending request the
	// supplied Membership has open in the supplied tenant. Used by
	// the application service to pre-validate the at-most-one-pending
	// invariant before mint AND by the requester's UI ("show my
	// pending elevations").
	GetPendingForMembership(ctx context.Context, tenantID tenant.ID, m membership.ID) ([]*Request, error)

	// ListPendingInTenant returns the keyset-paginated queue of Pending
	// requests of the whole tenant, newest first (created_at DESC, id DESC),
	// scoped to tenantID. Who may DECIDE a request is the authority policy's
	// call, not the store's: the approver queue filters this list through it
	// (ADR 0069 A6). reportsTo, when non-zero, keeps only the requests of
	// members whose manager is that membership (the queue of a manager who is
	// below the Admin tier, so it does not scan requests it can never decide).
	// First page passes the zero pagination.Cursor.
	ListPendingInTenant(
		ctx context.Context,
		tenantID tenant.ID,
		reportsTo membership.ID,
		pageSize int,
		cursor pagination.Cursor,
	) (pagination.Page[*Request], error)

	// ListOldestPending summarises the tenant's Pending requests that filter
	// keeps (the Home's approvals widget, whose cost must not grow with the
	// queue): how many wait, counted up to window (a LIMITed read), and the rows
	// longest-waiting of them, oldest first (created_at ASC, id ASC). The count
	// and the rows are ONE read of ONE set, so they never disagree; the count is
	// taken even when rows is zero.
	ListOldestPending(ctx context.Context, tenantID tenant.ID, filter PendingFilter, rows, window int) (OldestPending, error)

	// ListByRequester returns the keyset-paginated history of every
	// state for the supplied Requester Membership, scoped to tenantID.
	// Used by the requester's "my requests" UI.
	ListByRequester(
		ctx context.Context,
		tenantID tenant.ID,
		requester membership.ID,
		pageSize int,
		cursor pagination.Cursor,
	) (pagination.Page[*Request], error)
}

// ApproverQueueWindow bounds one approver-queue call: at most this many pending requests are
// examined, so a call costs a fixed number of reads however many requests wait.
const ApproverQueueWindow = 100
