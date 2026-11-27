// home_approvals_bridge.go — the composition-root bridge that gives the Home summary the
// caller's own approver queue (review RG1-I2). The approvals widget and the "permission
// requests" row of today must count exactly the requests GET /permission-requests?role=approver
// lists for the caller: a decider below the Admin tier only the requests of members who report
// to them (ADR 0076 W10), only requests they may deny (the authority policy), never their own.
// Those rules live in Identity's queue handler, which the Home may not import, so the bridge
// lives here and reads the queue itself.
package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// homeApprovals binds each Home request to its caller's approver queue.
type homeApprovals struct {
	queue identitycommand.ListDecidablePermissionRequestsHandler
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
	queue identitycommand.ListDecidablePermissionRequestsHandler
	names homefacts.IdentityReader
	actor authority.Actor
}

// Decides satisfies [homefacts.ApprovalQueue]: the queue's own pre-check on the token.
func (q approverQueue) Decides() bool {
	return q.actor.Valid() && q.actor.MayDecideAny(q.actor.TenantID())
}

// Decidable satisfies [homefacts.ApprovalQueue]. It walks the caller's queue to its end (the
// queue answers a bounded window of the pending requests per call; pending requests are few
// by nature, they get decided), counts what it may decide and keeps the oldest rows, then
// names their requesters in one call.
func (q approverQueue) Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error) {
	var out homefacts.Approvals
	var oldest []*permissionrequest.Request // newest first, the last `rows` seen
	var cursor pagination.Cursor
	for {
		res, err := q.queue.Handle(ctx, identitycommand.ListDecidablePermissionRequestsQuery{
			TenantID: tenant.ID(tenantID), Cursor: cursor, PageSize: pagination.MaxPageSize, Actor: q.actor,
		})
		if err != nil {
			return homefacts.Approvals{}, fmt.Errorf("home approvals: queue: %w", err)
		}
		for _, d := range res.Page.Items { // the queue is newest first
			out.Count++
			oldest = append(oldest, d.Request)
			if len(oldest) > rows {
				oldest = oldest[1:]
			}
		}
		if !res.Page.HasMore {
			break
		}
		if cursor, err = pagination.Decode(res.Page.NextCursor); err != nil {
			return homefacts.Approvals{}, fmt.Errorf("home approvals: next cursor: %w", err)
		}
	}
	if len(oldest) == 0 {
		return out, nil
	}
	slices.Reverse(oldest) // oldest first
	ids := make([]string, 0, len(oldest))
	for _, r := range oldest {
		ids = append(ids, r.RequesterMembershipID().String())
	}
	names, err := q.names.MemberNames(ctx, tenantID, ids)
	if err != nil {
		return homefacts.Approvals{}, fmt.Errorf("home approvals: requester names: %w", err)
	}
	for _, r := range oldest {
		out.Oldest = append(out.Oldest, homefacts.PendingRequest{
			ID: r.ID().String(), RequesterName: names[r.RequesterMembershipID().String()].Name, CreatedAt: r.CreatedAt(),
		})
	}
	return out, nil
}
