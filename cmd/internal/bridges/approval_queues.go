// approval_queues.go — the three approver queues the Home composes (home/app/query's
// ApprovalQueueHandler): each bridge converts one module's queue handler to the Home's own port and
// nothing more. The rules (what the caller may decide, the window, the sum and the oldest merge) live
// in Identity's and Orders' handlers and in the Home's query.
package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// HomePermissionRequests is Identity's permission-request queue as the Home reads it, for the caller
// the request context carries.
type HomePermissionRequests struct {
	Queue identityquery.OldestDecidablePermissionRequestsHandler
}

var _ homequery.PermissionRequestLister = HomePermissionRequests{}

// OldestDecidable satisfies [homequery.PermissionRequestLister].
func (b HomePermissionRequests) OldestDecidable(ctx context.Context, tenantID tenancy.ID, rows int) (homequery.PermissionRequests, error) {
	res, err := b.Queue.Handle(ctx, identityquery.OldestDecidablePermissionRequestsQuery{
		TenantID: tenant.ID(tenantID), Rows: rows, Actor: authn.AuthorityFrom(ctx),
	})
	if err != nil {
		return homequery.PermissionRequests{}, fmt.Errorf("permission requests: %w", err)
	}
	out := homequery.PermissionRequests{Count: res.Count, Capped: res.Capped}
	for _, r := range res.Oldest {
		out.Oldest = append(out.Oldest, homequery.PendingRow{ID: r.ID, RequesterMembershipID: r.RequesterMembershipID, CreatedAt: r.CreatedAt})
	}
	return out, nil
}

// HomeEmailChanges is Identity's email-change queue as the Home reads it, for the caller the request
// context carries.
type HomeEmailChanges struct {
	List identityquery.DecidableEmailChangeRequestsHandler
}

var _ homequery.EmailChangeLister = HomeEmailChanges{}

// Decidable satisfies [homequery.EmailChangeLister].
func (b HomeEmailChanges) Decidable(ctx context.Context, tenantID tenancy.ID, window int) (homequery.EmailChangeRequests, error) {
	res, err := b.List.Handle(ctx, identityquery.DecidableEmailChangeRequestsQuery{
		TenantID: tenant.ID(tenantID), Actor: authn.AuthorityFrom(ctx), PageSize: window,
	})
	if err != nil {
		return homequery.EmailChangeRequests{}, fmt.Errorf("email changes: %w", err)
	}
	out := homequery.EmailChangeRequests{HasMore: res.HasMore}
	for _, r := range res.Items {
		out.Rows = append(out.Rows, homequery.PendingRow{ID: r.ID, RequesterMembershipID: r.RequesterMembershipID, CreatedAt: r.CreatedAt})
	}
	return out, nil
}

// HomeOrderApprovals is Orders' approver queue as the Home reads it.
type HomeOrderApprovals struct {
	Queue ordersquery.OldestDecidableApprovalsHandler
}

var _ homequery.OrderApprovalLister = HomeOrderApprovals{}

// OldestDecidable satisfies [homequery.OrderApprovalLister].
func (b HomeOrderApprovals) OldestDecidable(ctx context.Context, tenantID tenancy.ID, c homequery.Caller, window, rows int) (homequery.OrderApprovals, error) {
	res, err := b.Queue.Handle(ctx, ordersquery.OldestDecidableQuery{
		TenantID: tenant.ID(tenantID), Caller: approvalCaller(c), Window: window, Rows: rows,
	})
	if err != nil {
		return homequery.OrderApprovals{}, fmt.Errorf("orders approvals: %w", err)
	}
	out := homequery.OrderApprovals{Count: res.Count, Capped: res.Capped}
	for _, v := range res.Oldest {
		out.Oldest = append(out.Oldest, ordersPending(v))
	}
	for _, k := range res.PerKind {
		out.PerKind = append(out.PerKind, homefacts.KindApprovals{Count: k.Count, Capped: k.Capped, Oldest: ordersPending(k.Oldest)})
	}
	return out, nil
}

// approvalCaller is the Home's caller as Orders' decide rule reads it.
func approvalCaller(c homequery.Caller) approval.Caller {
	return approval.Caller{
		MembershipID: membership.ID(c.MembershipID), Rank: c.Rank, Impersonating: c.Impersonating,
		MayApprove: func(k approval.Kind) bool {
			switch k {
			case approval.KindDiscount:
				return c.MayApproveDiscount
			case approval.KindWriteOff:
				return c.MayApproveWriteOff
			}
			return false // a kind the Home does not know is not approved by it
		},
	}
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
