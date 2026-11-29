// home_approvals_bridge.go — the composition-root bridge that gives the Home summary the
// caller's own approver queue (review RG1-I2). The approvals widget and the "permission
// requests" row of today must count exactly the requests GET /permission-requests?role=approver
// lists for the caller: a decider below the Admin tier only the requests of members who report
// to them (ADR 0076 W10), only requests they may deny (the authority policy), never their own.
// Those rules live in Identity's handlers, which the Home may not import, so the bridge lives
// here and reads Identity's bounded summary of the queue (review FG-I1): one window of the oldest
// pending requests, a fixed number of reads however long the queue is.
package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// homeApprovals binds each Home request to its caller's approver queue.
type homeApprovals struct {
	queue identitycommand.OldestDecidablePermissionRequestsHandler
	names homefacts.IdentityReader
}

// For satisfies [homeports.ApprovalsFor]: the caller's authority, read from the verified
// token the request carries (the same actor the approver queue route builds).
func (a homeApprovals) For(r *http.Request) homefacts.ApprovalQueue {
	return approverQueue{queue: a.queue, names: a.names, actor: authn.AuthorityFrom(r.Context())}
}

var _ homeports.ApprovalsFor = homeApprovals{}.For

// approverQueue is one caller's queue.
type approverQueue struct {
	queue identitycommand.OldestDecidablePermissionRequestsHandler
	names homefacts.IdentityReader
	actor authority.Actor
}

// Decides satisfies [homefacts.ApprovalQueue]: the queue's own pre-check on the token.
func (q approverQueue) Decides() bool {
	return q.actor.Valid() && q.actor.MayDecideAny(q.actor.TenantID())
}

// Decidable satisfies [homefacts.ApprovalQueue]. One bounded read of the oldest window; the
// longest-waiting rows are named in one call.
func (q approverQueue) Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error) {
	res, err := q.queue.Handle(ctx, identitycommand.OldestDecidablePermissionRequestsQuery{
		TenantID: tenant.ID(tenantID), Rows: rows, Actor: q.actor,
	})
	if err != nil {
		return homefacts.Approvals{}, fmt.Errorf("home approvals: queue: %w", err)
	}
	out := homefacts.Approvals{Count: res.Count, CountCapped: res.Capped}
	if len(res.Oldest) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(res.Oldest))
	for _, r := range res.Oldest {
		ids = append(ids, r.RequesterMembershipID().String())
	}
	names, err := q.names.MemberNames(ctx, tenantID, ids)
	if err != nil {
		return homefacts.Approvals{}, fmt.Errorf("home approvals: requester names: %w", err)
	}
	for _, r := range res.Oldest {
		out.Oldest = append(out.Oldest, homefacts.PendingRequest{
			ID: r.ID().String(), RequesterName: names[r.RequesterMembershipID().String()].Name, CreatedAt: r.CreatedAt(),
		})
	}
	return out, nil
}
