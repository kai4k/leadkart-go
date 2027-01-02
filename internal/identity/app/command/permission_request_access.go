package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Who may SEE a permission request and which requests are in an approver's
// queue are the same authority question as who may decide one (ADR 0069 A6):
// both read through the facts loader the approval commands use and ask the
// policy ([authority.Actor.MayDeny]), so visibility, the queue and the 403 on
// approve can never disagree. These are reads (no lock, no transaction); they
// live beside the loader because the loader is unexported.

// approverQueueWindow bounds one queue call: at most this many pending requests
// are examined; the distinct requesters in that window, their roles and their
// persons are each read ONCE for all of them, so one call costs a fixed number
// of reads in one transaction however many requests or approvers there are. A call may return fewer items than the window (the
// policy filtered the rest out); next_cursor continues after the last request
// examined.
const approverQueueWindow = permissionrequest.ApproverQueueWindow

// AuthorizePermissionRequestViewCommand asks whether Actor may read one request.
type AuthorizePermissionRequestViewCommand struct {
	TenantID  tenancy.ID
	RequestID permissionrequest.ID
	// Actor is built once by the port via query.AuthorityFrom; the zero value sees nothing.
	Actor authority.Actor
}

// AuthorizePermissionRequestViewHandler decides read visibility of one request:
// the requester, and anyone who may deny it (the policy's approver eligibility).
// Like approve and the queue it decides on the FRESH actor (the caller's own
// membership read again), in one read transaction.
type AuthorizePermissionRequestViewHandler struct {
	uow      pg.UnitOfWork
	requests permissionrequest.Repository
	facts    authorityFacts
	now      func() time.Time
}

// NewAuthorizePermissionRequestViewHandler wires the handler.
func NewAuthorizePermissionRequestViewHandler(uow pg.UnitOfWork, requests permissionrequest.Repository, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) AuthorizePermissionRequestViewHandler {
	if uow == nil || requests == nil || m == nil || r == nil || p == nil {
		panic("command: NewAuthorizePermissionRequestViewHandler uow, requests, memberships, roles and persons required")
	}
	if now == nil {
		panic("command: NewAuthorizePermissionRequestViewHandler now required")
	}
	return AuthorizePermissionRequestViewHandler{uow: uow, requests: requests, facts: authorityFacts{memberships: m, roles: r, persons: p}, now: now}
}

// Handle answers without error when the request exists in the tenant and Actor
// may see it, and reports whether Actor may approve it as asked (the queue's
// can_approve; false once it is decided, and for the requester). Every other outcome (missing, other tenant, not eligible, an actor who can no
// longer act, facts that cannot be loaded) is [ErrPermissionRequestNotFound],
// indistinguishable from a missing id.
func (h AuthorizePermissionRequestViewHandler) Handle(ctx context.Context, cmd AuthorizePermissionRequestViewCommand) (canApprove bool, err error) {
	if cmd.TenantID.IsZero() || cmd.RequestID.IsZero() {
		return false, errors.New("authorize_permission_request_view: tenant id and request id required")
	}
	if !cmd.Actor.Valid() {
		return false, ErrPermissionRequestNotFound
	}
	now := h.now()
	err = h.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(cmd.TenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		actor, err := h.facts.freshActor(ctx, cmd.TenantID, cmd.Actor, now)
		if errors.Is(err, authority.ErrNoAuthority) {
			return ErrPermissionRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("authorize_permission_request_view: %w", err)
		}
		req, err := h.requests.GetByID(ctx, cmd.TenantID, cmd.RequestID)
		if err != nil {
			if errors.Is(err, permissionrequest.ErrNotFound) {
				return ErrPermissionRequestNotFound
			}
			return fmt.Errorf("authorize_permission_request_view: %w", err)
		}
		if req.RequesterMembershipID() == actor.MembershipID() {
			return nil
		}
		requesterM, requester, err := h.facts.memberByID(ctx, cmd.TenantID, req.RequesterMembershipID(), now)
		if noMemberToDecide(err) {
			return ErrPermissionRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("authorize_permission_request_view: %w", err)
		}
		if requester, err = h.facts.withEffectiveManager(ctx, cmd.TenantID, requesterM, requester, now); err != nil {
			return fmt.Errorf("authorize_permission_request_view: %w", err)
		}
		if actor.MayDeny(requester) != nil {
			return ErrPermissionRequestNotFound
		}
		canApprove = req.State() == permissionrequest.StatePending && mayApproveAsAsked(actor, requester, req)
		return nil
	})
	return canApprove, err
}

// mayApproveAsAsked is can_approve: the stored permission is requestable and within actor's authority.
func mayApproveAsAsked(actor authority.Actor, requester authority.Member, req *permissionrequest.Request) bool {
	name := req.Permission().Name()
	return permission.IsRequestable(name) && actor.MayApprove(requester, name) == nil
}

// queueFilter is the store filter of q: the civil dates become instants of the business day.
func queueFilter(q ListDecidablePermissionRequestsQuery, reportsTo memberid.ID) permissionrequest.QueueFilter {
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
	f := permissionrequest.QueueFilter{ReportsTo: reportsTo, Requesters: q.Requesters, NewestFirst: q.NewestFirst}
	if from := q.Created.From; from != nil {
		v := expiry.DayStart(*from, offset)
		f.CreatedFrom = &v
	}
	if to := q.Created.To; to != nil {
		v := expiry.DayStart(to.AddDate(0, 0, 1), offset)
		f.CreatedBefore = &v
	}
	return f
}

// ListDecidablePermissionRequestsQuery asks for one window of the approver queue.
type ListDecidablePermissionRequestsQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	// Requesters and Created narrow the queue (none and the zero range: everything); Created is civil business
	// dates, both inclusive. NewestFirst reverses the default oldest-first order.
	Requesters  []memberid.ID
	Created     listquery.DateRange
	NewestFirst bool
	// Actor is built once by the port via query.AuthorityFrom; the zero value is refused.
	Actor authority.Actor
}

// DecidableRequest is one request in the approver queue: the caller may deny
// it, and CanApprove says whether they may also approve it as asked (the
// stored permission within their authority: approve succeeds iff CanApprove,
// barring a state change since the list was read).
type DecidableRequest struct {
	Request    *permissionrequest.Request
	CanApprove bool
}

// ListDecidablePermissionRequestsResult is one window of the approver queue.
type ListDecidablePermissionRequestsResult struct {
	Page pagination.Page[DecidableRequest]
}

// ListDecidablePermissionRequestsHandler lists the pending requests the caller
// may decide under the policy: exactly those [authority.Actor.MayDeny] accepts,
// so none of them answers 403 on deny for authority reasons, each flagged with
// whether approving it would also pass ([authority.Actor.MayApprove]).
type ListDecidablePermissionRequestsHandler struct {
	uow      pg.UnitOfWork
	requests permissionrequest.Repository
	facts    authorityFacts
	now      func() time.Time
}

// NewListDecidablePermissionRequestsHandler wires the handler.
func NewListDecidablePermissionRequestsHandler(uow pg.UnitOfWork, requests permissionrequest.Repository, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) ListDecidablePermissionRequestsHandler {
	if uow == nil || requests == nil || m == nil || r == nil || p == nil {
		panic("command: NewListDecidablePermissionRequestsHandler uow, requests, memberships, roles and persons required")
	}
	if now == nil {
		panic("command: NewListDecidablePermissionRequestsHandler now required")
	}
	return ListDecidablePermissionRequestsHandler{uow: uow, requests: requests, facts: authorityFacts{memberships: m, roles: r, persons: p}, now: now}
}

// Handle examines one bounded window of the tenant's pending requests (see
// [approverQueueWindow]) and keeps those the caller may decide.
//
// Cost: a caller whose token says they can decide nothing
// ([authority.Actor.MayDecideAny]) gets an empty page without a single read.
// Otherwise the caller is re-read once (the fresh actor, three reads) and, when
// the stored facts say the same, the rest follows. A decider below the Admin tier sees only the
// requests of members who report to them (the filter is in the SQL), so the
// window is never spent on requests they can never decide. Everything else runs
// in ONE read transaction: one list, one membership read per distinct requester,
// one role read and one person read for all of them.
func (h ListDecidablePermissionRequestsHandler) Handle(ctx context.Context, q ListDecidablePermissionRequestsQuery) (ListDecidablePermissionRequestsResult, error) {
	if q.TenantID.IsZero() {
		return ListDecidablePermissionRequestsResult{}, errors.New("list_decidable_permission_requests: tenant id required")
	}
	if !q.Actor.Valid() {
		return ListDecidablePermissionRequestsResult{}, authority.ErrNoAuthority
	}
	out := pagination.Page[DecidableRequest]{Items: []DecidableRequest{}}
	if !q.Actor.MayDecideAny(q.TenantID) {
		return ListDecidablePermissionRequestsResult{Page: out}, nil
	}
	window := min(pagination.ClampPageSize(q.PageSize), approverQueueWindow)
	now := h.now()
	err := h.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(q.TenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		// The caller is decided on the stored facts, like the approve and deny
		// commands decide them, so can_approve is what approve will answer.
		actor, err := h.facts.freshActor(ctx, q.TenantID, q.Actor, now)
		if err != nil {
			return err
		}
		if !actor.MayDecideAny(q.TenantID) {
			return nil
		}
		page, err := h.requests.ListPendingInTenant(ctx, q.TenantID, queueFilter(q, queueScope(actor, q.TenantID)), window, q.Cursor)
		if err != nil {
			return fmt.Errorf("list pending: %w", err)
		}
		out.HasMore, out.NextCursor = page.HasMore, page.NextCursor
		members, err := h.facts.requesters(ctx, q.TenantID, actor, page.Items, now)
		if err != nil {
			return err
		}
		for _, req := range page.Items {
			m, ok := members[req.RequesterMembershipID()]
			if !ok || actor.MayDeny(m) != nil {
				continue // never one's own request; not decidable; requester cannot be projected
			}
			out.Items = append(out.Items, DecidableRequest{
				Request:    req,
				CanApprove: mayApproveAsAsked(actor, m, req),
			})
		}
		return nil
	})
	if err != nil {
		return ListDecidablePermissionRequestsResult{}, fmt.Errorf("list_decidable_permission_requests: %w", err)
	}
	return ListDecidablePermissionRequestsResult{Page: out}, nil
}

// queueScope is whose requests the SQL keeps for actor: the whole tenant (the zero id) for the
// Admin tier, otherwise only the members who report to the actor.
func queueScope(actor authority.Actor, tenantID tenancy.ID) memberid.ID {
	if actor.DecidesWholeTenant(tenantID) {
		return ""
	}
	return actor.MembershipID()
}

// decidableFilter is [authority.Actor.MayDeny] for actor's queue in tenantID, in the store's terms
// (review FA-I4), so a count of it is the set the policy lets actor decide:
//   - the reports-to scope of a decider below the Admin tier ([queueScope]; the store follows a
//     manager who has left up to the next one, as [authorityFacts.withEffectiveManager] does);
//   - never actor's own request (ErrSelfTarget);
//   - only the members actor strictly outranks ([authority.Actor.RequesterRankFloor]; an exempt
//     actor is not bound).
//
// The rest of MayDeny holds for every stored row: the requester's membership, person and roles
// always load (the request's foreign key cascades with its membership, the membership's person and
// the role assignment's same-tenant role are foreign keys too), the tenant is the store's own
// predicate, and the actor-side rules (a valid, non-impersonating actor; identity.roles.approve for a
// decider below the Admin tier) are [authority.Actor.MayDecideAny], checked on the fresh actor before
// the store is asked. A requester who has left stays decidable (they may still be denied; approving
// answers 409), so they stay in the count as they stay in the queue.
func decidableFilter(actor authority.Actor, tenantID tenancy.ID) permissionrequest.PendingFilter {
	floor, bound := actor.RequesterRankFloor(tenantID)
	return permissionrequest.PendingFilter{
		ReportsTo: queueScope(actor, tenantID), Excluding: actor.MembershipID(),
		RankBound: bound, RankFloor: floor.Int(),
	}
}

// requesters projects each DISTINCT requester of reqs once (the caller's own
// requests excluded); a requester who is gone or whose roles do not load is
// absent from the result.
func (f authorityFacts) requesters(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, reqs []*permissionrequest.Request, now time.Time) (map[memberid.ID]authority.Member, error) {
	var ids []memberid.ID
	seen := make(map[memberid.ID]struct{}, len(reqs))
	for _, req := range reqs {
		rid := req.RequesterMembershipID()
		if _, dup := seen[rid]; dup || rid == actor.MembershipID() {
			continue
		}
		seen[rid] = struct{}{}
		ids = append(ids, rid)
	}
	loaded, err := f.memberships.GetByIDs(ctx, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("load requesters: %w", err)
	}
	results, err := f.projectBatch(ctx, tenantID, loaded, now)
	if err != nil {
		return nil, err
	}
	out := make(map[memberid.ID]authority.Member, len(results))
	for i, r := range results {
		if r.err != nil {
			continue
		}
		member := r.member
		// An actor who is the stored manager is the effective manager (they are active, they are
		// acting); only the others pay for the walk up. The Admin tier decides by rank, not by link.
		if !actor.DecidesWholeTenant(tenantID) && loaded[i].ReportsTo() != actor.MembershipID() {
			var werr error
			if member, werr = f.withEffectiveManager(ctx, tenantID, loaded[i], member, now); werr != nil {
				return nil, werr
			}
		}
		out[loaded[i].ID()] = member
	}
	return out, nil
}
