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
	// Count is how many requests of the window the caller may decide. When Capped it is a floor.
	Count int64
	// Capped says more requests wait beyond the window, so Count is "at least".
	Capped bool
	// Oldest are the longest-waiting decidable requests, oldest first, at most Rows.
	Oldest []*permissionrequest.Request
}

// OldestDecidablePermissionRequestsHandler is the approver queue's bounded summary for the Home
// (review FG-I1): it reads ONE window of the oldest pending requests ([approverQueueWindow], one
// extra row to know whether more wait) and applies the queue's own rules to it ([authority.Actor.MayDeny]
// on the effective manager, never the caller's own request, the SQL's reports-to filter for a decider
// below the Admin tier). Its cost is a fixed number of reads in one transaction however many
// requests wait; the count is exact up to the window and a floor beyond it.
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
		reqs, err := h.requests.ListOldestPending(ctx, q.TenantID, queueScope(actor, q.TenantID), approverQueueWindow+1)
		if err != nil {
			return fmt.Errorf("list oldest pending: %w", err)
		}
		if out.Capped = len(reqs) > approverQueueWindow; out.Capped {
			reqs = reqs[:approverQueueWindow]
		}
		members, err := h.facts.requesters(ctx, q.TenantID, actor, reqs, now)
		if err != nil {
			return err
		}
		for _, req := range reqs {
			if m, ok := members[req.RequesterMembershipID()]; !ok || actor.MayDeny(m) != nil {
				continue // never one's own request; not decidable; requester cannot be projected
			}
			out.Count++
			if len(out.Oldest) < q.Rows {
				out.Oldest = append(out.Oldest, req)
			}
		}
		return nil
	})
	if err != nil {
		return OldestDecidablePermissionRequestsResult{}, fmt.Errorf("oldest_decidable_permission_requests: %w", err)
	}
	return out, nil
}
