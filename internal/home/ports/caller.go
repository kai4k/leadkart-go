package ports

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// CallerAuthority says what the caller on ctx may decide in the Identity queues the Home counts: permission
// requests, and email changes (sign-in credentials). The host binds it to Identity's authority policy; the
// Home never sees that policy. Nil decides nothing.
type CallerAuthority func(ctx context.Context) (decidesPermissions, decidesEmailChanges bool)

// callerOf reads who is asking from the verified token the request carries: the member, the rank and
// whether a platform session is impersonating, with what each approver queue's own pre-check says
// about the caller's authority (a decider of permission requests, a manager of sign-in credentials,
// the approving permissions of Orders' two kinds).
func callerOf(ctx context.Context, authority CallerAuthority) query.Caller {
	claims, ok := authn.ClaimsFromContext(ctx)
	if !ok || claims == nil {
		return query.Caller{}
	}
	var decidesPermissions, decidesEmailChanges bool
	if authority != nil {
		decidesPermissions, decidesEmailChanges = authority(ctx)
	}
	orders := permission.IdentityPermissions.Orders
	return query.Caller{
		MembershipID:        claims.MembershipID,
		Rank:                claims.Rank,
		Impersonating:       claims.IsImpersonation(),
		DecidesPermissions:  decidesPermissions,
		DecidesEmailChanges: decidesEmailChanges,
		MayApproveDiscount:  authn.Satisfies(ctx, orders.Discounts.Approve),
		MayApproveWriteOff:  authn.Satisfies(ctx, orders.WriteOffs.Approve),
	}
}
