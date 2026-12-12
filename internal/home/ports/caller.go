package ports

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// callerOf reads who is asking from the verified token the request carries: the member, the rank and
// whether a platform session is impersonating, with what each approver queue's own pre-check says
// about the caller's authority (a decider of permission requests, a manager of sign-in credentials,
// the approving permissions of Orders' two kinds).
func callerOf(ctx context.Context) query.Caller {
	claims, ok := authn.ClaimsFromContext(ctx)
	if !ok || claims == nil {
		return query.Caller{}
	}
	actor := authn.AuthorityFrom(ctx)
	orders := permission.IdentityPermissions.Orders
	return query.Caller{
		MembershipID:        claims.MembershipID,
		Rank:                claims.Rank,
		Impersonating:       claims.IsImpersonation(),
		DecidesPermissions:  actor.Valid() && actor.MayDecideAny(actor.TenantID()),
		DecidesEmailChanges: actor.Valid() && actor.MayManageCredentialsIn(actor.TenantID()) == nil,
		MayApproveDiscount:  authn.Satisfies(ctx, orders.Discounts.Approve),
		MayApproveWriteOff:  authn.Satisfies(ctx, orders.WriteOffs.Approve),
	}
}
