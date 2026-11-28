package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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
	Oldest []*permissionrequest.Request
}

// OldestDecidablePermissionRequestsHandler is the approver queue's bounded summary for the Home
// (reviews FG-I1, FA-I4): ONE store read of the requests the caller may decide ([decidableFilter]:
// [authority.Actor.MayDeny] in the store's terms) answers both the count, up to
// [approverQueueWindow] plus one row to know whether more wait, and the oldest Rows of that same
// set, so the count and the rows never disagree. Its cost is a fixed number of reads in one
// transaction however many requests wait; the count is exact up to the window and a floor beyond it.
type OldestDecidablePermissionRequestsHandler struct {
	uow      pg.UnitOfWork
	requests permissionrequest.Repository
	facts    authorityFacts
	now      func() time.Time
}

// NewOldestDecidablePermissionRequestsHandler wires the handler.
func NewOldestDecidablePermissionRequestsHandler(uow pg.UnitOfWork, requests permissionrequest.Repository, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) OldestDecidablePermissionRequestsHandler {
	if uow == nil || requests == nil || m == nil || r == nil || p == nil {
		panic("command: NewOldestDecidablePermissionRequestsHandler uow, requests, memberships, roles and persons required")
	}
	if now == nil {
		now = time.Now
	}
	return OldestDecidablePermissionRequestsHandler{uow: uow, requests: requests, facts: authorityFacts{memberships: m, roles: r, persons: p}, now: now}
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
		actor, err := h.facts.freshActor(ctx, q.TenantID, q.Actor, now)
		if err != nil {
			return err
		}
		if !actor.MayDecideAny(q.TenantID) {
			return nil
		}
		// One read of one set: the store keeps exactly what the caller may decide and answers both the
		// count (up to one past the window) and the oldest rows of it, so the two never disagree.
		got, err := h.requests.ListOldestPending(ctx, q.TenantID, decidableFilter(actor, q.TenantID), max(q.Rows, 0), approverQueueWindow+1)
		if err != nil {
			return fmt.Errorf("list oldest pending: %w", err)
		}
		out.Count, out.Capped, out.Oldest = int64(min(got.Waiting, approverQueueWindow)), got.Waiting > approverQueueWindow, got.Requests
		return nil
	})
	if err != nil {
		return OldestDecidablePermissionRequestsResult{}, fmt.Errorf("oldest_decidable_permission_requests: %w", err)
	}
	return out, nil
}
