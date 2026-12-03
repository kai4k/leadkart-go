package emailchange

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists [Request] aggregates. identity.email_change_requests is RLS+FORCE
// on tenant_id. Every method takes the tenant EXPLICITLY (ADR 0062); the zero tenant
// means every company and is read and written under the platform scope: LeadKart staff
// deciding through the platform surface. Inside a unit of work every method joins it.
type Repository interface {
	// Add stores a new Pending request and drains its events. [ErrPendingExists] when the
	// person already has a pending request (uq_email_change_requests_pending).
	Add(ctx context.Context, r *Request) error

	// UpdateByID loads the request under its row lock, lets fn change it, persists it and
	// drains its events when fn answers true. [ErrNotFound] when the scope has no such row.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Request) (bool, error)) error

	// GetByID returns the request, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Request, error)

	// GetPendingForPerson returns the person's pending request in the scope, or
	// [ErrNotFound] when there is none.
	GetPendingForPerson(ctx context.Context, tenantID tenant.ID, personID person.ID) (*Request, error)

	// ListPending is the keyset-paginated queue of pending requests that approver decides,
	// oldest first (created_at ASC, id ASC): one company's queue, or with the zero tenant
	// every company's (the staff queue; there the zero approver lists every pending request).
	ListPending(ctx context.Context, tenantID tenant.ID, approver Approver, pageSize int, cursor pagination.Cursor) (pagination.Page[*Request], error)

	// ListByRequester is the requester's history, every state, newest first
	// (created_at DESC, id DESC).
	ListByRequester(ctx context.Context, tenantID tenant.ID, requester membership.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*Request], error)
}
