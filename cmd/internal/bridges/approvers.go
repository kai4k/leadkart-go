package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// Approvers binds the Notifications port of the nearest approver to Orders' NearestApproverHandler,
// which owns the rule (the approval domain's NearestApprover) and reads its facts through the
// candidate readers of approver_candidates.go. The handler is built once, in wiring.
type Approvers struct {
	Nearest ordersquery.NearestApproverHandler
}

var _ notificationscommand.ApproverResolver = Approvers{}

// NearestApprover satisfies [notificationscommand.ApproverResolver].
func (b Approvers) NearestApprover(ctx context.Context, ask notificationscommand.ApprovalAsk) (membership.ID, error) {
	to, err := b.Nearest.Handle(ctx, ordersquery.NearestApproverQuery{
		TenantID: ask.TenantID, Kind: approval.Kind(ask.Kind), Value: ask.Value, Requester: ask.Requester, RequesterRank: ask.RequesterRank,
	})
	return membership.ID(to), err
}
