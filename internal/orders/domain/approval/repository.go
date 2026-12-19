package approval

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists [Request] aggregates. Add translates the partial unique index (one pending
// request per quotation, one per invoice) to [ErrAlreadyPending].
type Repository interface {
	Add(ctx context.Context, r *Request) error
	// GetByID returns the request or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Request, error)
	// UpdateByID locks, loads and runs mutator; (true, nil) persists the state and the events.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Request) (bool, error)) error
	// ListOpenByQuotation returns the ids of the quotation's pending and approved discount requests.
	ListOpenByQuotation(ctx context.Context, tenantID tenant.ID, quotationID string) ([]ID, error)
	// ExistsApprovedForRevision reports whether the quotation revision has an approved discount request.
	ExistsApprovedForRevision(ctx context.Context, tenantID tenant.ID, quotationID string, revision int64) (bool, error)
	// GetLatestForRevision returns the newest discount request on the quotation revision, any state,
	// or nil when there is none.
	GetLatestForRevision(ctx context.Context, tenantID tenant.ID, quotationID string, revision int64) (*Request, error)
	// ListByFilter returns one keyset page of requests, in the filter's order.
	ListByFilter(ctx context.Context, tenantID tenant.ID, f ListFilter) ([]*Request, error)
}

// ListFilter selects a page. Mine lists the requester's own requests (any state). Otherwise it is
// the decide box: pending requests of the members in Requesters (nil means every member: the
// Administrator tier), each of rank strictly below MaxSeniorRank (the requester rank must be
// greater), never the caller's own, of one kind within the kind's limit.
type ListFilter struct {
	Kind Kind // "" = every kind (Mine only)
	Mine bool
	// Caller is the member listing.
	Caller membership.ID
	// Requesters bounds the decide box to the caller's subtree; nil = no bound.
	Requesters []membership.ID
	// CallerRank: requests whose requester_rank is greater (more junior) only.
	CallerRank int
	// MaxValue: requested value at most this (the caller's limit for Kind); nil = no limit.
	MaxValue *int64
	// OldestFirst reads the decide box longest-waiting first, Limit rows, no keyset (the Home window).
	OldestFirst bool
	// Ascending reads oldest first, keyset; otherwise newest first.
	Ascending bool
	// Keyset: (created_at, id) strictly past the cursor in the read's order; an empty CursorID = first page.
	CursorCreatedAt time.Time
	CursorID        ID
	Limit           int
}
