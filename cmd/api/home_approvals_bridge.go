// home_approvals_bridge.go — the composition-root bridge that gives the Home summary the
// caller's own approver queue (review RG1-I2): one queue over two approval machines, Identity's
// permission requests and Orders' discount and write-off requests (approvals design 2026-11-29).
// The approvals widget must count exactly what the two queues list for the caller:
// GET /permission-requests?role=approver (a decider below the Admin tier only the requests of
// members who report to them, ADR 0076 W10; only requests they may deny; never their own) and
// GET /orders/approvals?box=to_decide (the same rule, extended with the rank tier's limit). Those
// rules live in the two modules' handlers, which the Home may not import, so the bridge lives
// here and reads each module's bounded window (review FG-I1): a fixed number of reads however
// long the queues are. count is the sum, count_capped the OR, the rows the oldest across both.
package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	ordersdecide "github.com/leadkart/leadkart-go/internal/orders/app/decide"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// ordersApprovalWindow is how many of each kind's oldest pending requests the Home reads: the
// same window as Identity's queue (100), beyond which the count is a floor.
const ordersApprovalWindow = 100

// homeApprovals binds each Home request to its caller's approver queue.
type homeApprovals struct {
	queue  identitycommand.OldestDecidablePermissionRequestsHandler
	orders ordersquery.OldestDecidableApprovalsHandler
	names  homefacts.IdentityReader
}

// For satisfies [homeports.ApprovalsFor]: the caller's authority, read from the verified token the
// request carries (the same actor the approver queue routes build).
func (a homeApprovals) For(r *http.Request) homefacts.ApprovalQueue {
	return approverQueue{
		queue: a.queue, orders: a.orders, names: a.names,
		actor: authn.AuthorityFrom(r.Context()), caller: ordersCaller(r),
	}
}

var _ homeports.ApprovalsFor = homeApprovals{}.For

// ordersCaller is the caller as Orders' decide rule reads it (the orders port's own reading of the
// token, restated here because the Home may not import that port).
func ordersCaller(r *http.Request) ordersdecide.Caller {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok || c == nil {
		return ordersdecide.Caller{}
	}
	ctx := r.Context()
	p := permission.IdentityPermissions.Orders
	return ordersdecide.Caller{
		MembershipID: membership.ID(c.MembershipID), Rank: c.Rank, Impersonating: c.IsImpersonation(),
		MayApprove: func(k approval.Kind) bool {
			if k == approval.KindDiscount {
				return authn.Satisfies(ctx, p.Discounts.Approve)
			}
			return authn.Satisfies(ctx, p.WriteOffs.Approve)
		},
	}
}

// approverQueue is one caller's queue.
type approverQueue struct {
	queue  identitycommand.OldestDecidablePermissionRequestsHandler
	orders ordersquery.OldestDecidableApprovalsHandler
	names  homefacts.IdentityReader
	actor  authority.Actor
	caller ordersdecide.Caller
}

func (q approverQueue) decidesPermissions() bool {
	return q.actor.Valid() && q.actor.MayDecideAny(q.actor.TenantID())
}

func (q approverQueue) decidesOrders() bool {
	c := q.caller
	return c.MembershipID != "" && !c.Impersonating && c.Rank != nil &&
		(c.Permitted(approval.KindDiscount) || c.Permitted(approval.KindWriteOff))
}

// Decides satisfies [homefacts.ApprovalQueue]: either queue's own pre-check on the token.
func (q approverQueue) Decides() bool { return q.decidesPermissions() || q.decidesOrders() }

// Decidable satisfies [homefacts.ApprovalQueue]: one bounded read of each queue; the
// longest-waiting rows across both are named in one call.
func (q approverQueue) Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error) {
	var (
		out    homefacts.Approvals
		oldest []homefacts.PendingRequest
		ids    []string
		// requesterOf is each permission request's requester, named once the rows are cut.
		requesterOf = map[string]string{}
	)
	if q.decidesPermissions() {
		res, err := q.queue.Handle(ctx, identitycommand.OldestDecidablePermissionRequestsQuery{
			TenantID: tenant.ID(tenantID), Rows: rows, Actor: q.actor,
		})
		if err != nil {
			return homefacts.Approvals{}, fmt.Errorf("home approvals: queue: %w", err)
		}
		out.Count, out.CountCapped = res.Count, res.Capped
		for _, r := range res.Oldest {
			ids = append(ids, r.RequesterMembershipID().String())
			requesterOf[r.ID().String()] = r.RequesterMembershipID().String()
			oldest = append(oldest, homefacts.PendingRequest{ID: r.ID().String(), CreatedAt: r.CreatedAt()})
		}
		if res.Count > 0 && len(oldest) > 0 {
			out.ByKind = map[string]homefacts.KindApprovals{"": {Count: res.Count, Capped: res.Capped, Oldest: oldest[0]}}
		}
	}
	if q.decidesOrders() {
		res, err := q.orders.Handle(ctx, ordersquery.OldestDecidableQuery{
			TenantID: tenant.ID(tenantID), Caller: q.caller, Window: ordersApprovalWindow,
		})
		if err != nil {
			return homefacts.Approvals{}, fmt.Errorf("home approvals: orders queue: %w", err)
		}
		out.Count += res.Count
		out.CountCapped = out.CountCapped || res.Capped
		for _, v := range res.Oldest { // oldest first across both kinds
			p := ordersPending(v)
			oldest = append(oldest, p)
			if out.ByKind == nil {
				out.ByKind = map[string]homefacts.KindApprovals{}
			}
			if _, seen := out.ByKind[p.Kind]; !seen {
				c := res.PerKind[approval.Kind(v.Kind)]
				out.ByKind[p.Kind] = homefacts.KindApprovals{Count: c.Count, Capped: c.Capped, Oldest: p}
			}
		}
	}
	slices.SortStableFunc(oldest, func(a, b homefacts.PendingRequest) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if len(oldest) > rows {
		oldest = oldest[:rows]
	}
	if len(ids) > 0 {
		names, err := q.names.MemberNames(ctx, tenantID, ids)
		if err != nil {
			return homefacts.Approvals{}, fmt.Errorf("home approvals: requester names: %w", err)
		}
		for i := range oldest {
			if m, ok := requesterOf[oldest[i].ID]; ok {
				oldest[i].RequesterName = names[m].Name
			}
		}
		if k, ok := out.ByKind[""]; ok {
			k.Oldest.RequesterName = names[requesterOf[k.Oldest.ID]].Name
			out.ByKind[""] = k
		}
	}
	out.Oldest = oldest
	return out, nil
}

// ordersPending is one Orders request as a Home row: a discount override (its discount against the
// requester's limit) or a write-off (its amount), with the document number.
func ordersPending(v ordersquery.ApprovalView) homefacts.PendingRequest {
	p := homefacts.PendingRequest{ID: v.ID, RequesterName: v.RequesterName, CreatedAt: v.CreatedAt, Ref: v.Ref}
	if v.Kind == string(approval.KindDiscount) {
		p.Kind = homefacts.ApprovalKindDiscountOverride
		p.DetailBps, p.LimitBps = v.RequestedValue, v.LimitAtRequest
		return p
	}
	p.Kind = homefacts.ApprovalKindWriteOff
	p.AmountPaise = v.RequestedValue
	return p
}
