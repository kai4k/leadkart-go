package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ApproverAuthorityReadModel is the authority facts an approver queue reads in its own
// transaction: the caller's fresh standing, the store's terms for what they may decide, and
// which requesters' credentials they may manage. The command side's authority facts loader
// implements it, so a queue and a decision can never disagree (ADR 0069 A6).
type ApproverAuthorityReadModel interface {
	// FreshActor is the token's actor with the facts read now.
	FreshActor(ctx context.Context, tenantID tenant.ID, token authority.Actor, now time.Time) (authority.Actor, error)
	// DecidableFilter is [authority.Actor.MayDeny] for the actor's queue, in the store's terms.
	DecidableFilter(actor authority.Actor, tenantID tenant.ID) permissionrequest.PendingFilter
	// ManageableRequesters are the requesters among ids whose sign-in the actor may change
	// ([authority.Actor.MayManageCredentials]).
	ManageableRequesters(ctx context.Context, tenantID tenant.ID, actor authority.Actor, ids []membership.ID, now time.Time) (map[membership.ID]bool, error)
}
