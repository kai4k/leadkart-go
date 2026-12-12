package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OldestPendingReader is the read model of a tenant's pending permission requests that a filter
// keeps: how many wait, counted up to a window, and the longest-waiting of them. The permission
// request repository satisfies it.
type OldestPendingReader interface {
	ListOldestPending(ctx context.Context, tenantID tenant.ID, filter permissionrequest.PendingFilter, rows, window int) (permissionrequest.OldestPending, error)
}

// OldestDecidablePermissionRequestsQuery asks for the longest-waiting requests the caller may decide.
type OldestDecidablePermissionRequestsQuery struct {
	TenantID tenant.ID
	// Rows is how many of the oldest decidable requests to return.
	Rows int
	// Actor is built once by the port via authn.AuthorityFrom; the zero value is refused.
	Actor authority.Actor
}

// OldestDecidablePermissionRequestsResult is the bounded summary of the approver queue.
type OldestDecidablePermissionRequestsResult struct {
	// Count is how many requests the caller may decide (the set the approver queue lists), counted
	// up to the queue window. When Capped it is a floor.
	Count int64
	// Capped says more requests wait beyond the window, so Count is "at least".
	Capped bool
	// Oldest are the longest-waiting of the counted requests, oldest first, at most Rows.
	Oldest []PermissionRequestView
}

// OldestDecidablePermissionRequestsHandler is the approver queue's bounded summary for the Home
// (reviews FG-I1, FA-I4): ONE store read of the requests the caller may decide answers both the
// count, up to [permissionrequest.ApproverQueueWindow] plus one row to know whether more wait, and
// the oldest Rows of that same set, so the count and the rows never disagree. Its cost is a fixed
// number of reads in one transaction however many requests wait; the count is exact up to the
// window and a floor beyond it.
type OldestDecidablePermissionRequestsHandler struct {
	uow       pg.UnitOfWork
	requests  OldestPendingReader
	authority ApproverAuthorityReadModel
	now       func() time.Time
}

// NewOldestDecidablePermissionRequestsHandler wires the handler.
func NewOldestDecidablePermissionRequestsHandler(uow pg.UnitOfWork, requests OldestPendingReader, a ApproverAuthorityReadModel, now func() time.Time) OldestDecidablePermissionRequestsHandler {
	if uow == nil || requests == nil || a == nil || now == nil {
		panic("query: NewOldestDecidablePermissionRequestsHandler uow, requests, authority and now required")
	}
	return OldestDecidablePermissionRequestsHandler{uow: uow, requests: requests, authority: a, now: now}
}

// Handle answers the summary. A caller whose token says they can decide nothing costs no read.
func (h OldestDecidablePermissionRequestsHandler) Handle(ctx context.Context, q OldestDecidablePermissionRequestsQuery) (OldestDecidablePermissionRequestsResult, error) {
	if q.TenantID.IsZero() {
		return OldestDecidablePermissionRequestsResult{}, errors.New("oldest_decidable_permission_requests: tenant id required")
	}
	if !q.Actor.Valid() {
		return OldestDecidablePermissionRequestsResult{}, authority.ErrNoAuthority
	}
	var out OldestDecidablePermissionRequestsResult
	if !q.Actor.MayDecideAny(q.TenantID) {
		return out, nil
	}
	now := h.now()
	err := h.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(q.TenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		actor, err := h.authority.FreshActor(ctx, q.TenantID, q.Actor, now)
		if err != nil {
			return err
		}
		if !actor.MayDecideAny(q.TenantID) {
			return nil
		}
		window := permissionrequest.ApproverQueueWindow
		// One read of one set: the store keeps exactly what the caller may decide and answers both the
		// count (up to one past the window) and the oldest rows of it, so the two never disagree.
		got, err := h.requests.ListOldestPending(ctx, q.TenantID, h.authority.DecidableFilter(actor, q.TenantID), max(q.Rows, 0), window+1)
		if err != nil {
			return fmt.Errorf("list oldest pending: %w", err)
		}
		out.Count, out.Capped = int64(min(got.Waiting, window)), got.Waiting > window
		for _, r := range got.Requests {
			out.Oldest = append(out.Oldest, projectPermissionRequest(r))
		}
		return nil
	})
	if err != nil {
		return OldestDecidablePermissionRequestsResult{}, fmt.Errorf("oldest_decidable_permission_requests: %w", err)
	}
	return out, nil
}
