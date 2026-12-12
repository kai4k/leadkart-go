package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// RankedHolders reads the active members holding any of the permissions, with their rank (Identity).
type RankedHolders interface {
	ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]identityadapters.RankedHolder, error)
}

// AncestorReader walks the reporting tree up from a member (Identity's ReportingTreePG).
type AncestorReader interface {
	// Ancestors returns the managers above a member, nearest first, inactive and left ones included.
	Ancestors(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// Approvers binds the Notifications port of the nearest approver to Orders' NearestApproverHandler,
// which reads the requester's ancestors, the holders of the approving permission with their ranks,
// and the company's limits. The choice itself is the approval domain's rule.
type Approvers struct {
	Tree    AncestorReader
	Holders RankedHolders
	Policy  ordersquery.PolicyReader
}

var _ notificationscommand.ApproverResolver = Approvers{}

// NearestApprover satisfies [notificationscommand.ApproverResolver].
func (b Approvers) NearestApprover(ctx context.Context, ask notificationscommand.ApprovalAsk) (membership.ID, error) {
	kind, err := approval.ParseKind(ask.Kind)
	if err != nil {
		return "", fmt.Errorf("approvers: %w", err)
	}
	to, err := ordersquery.NewNearestApproverHandler(rankedHolders{b.Holders}, b.Tree, b.Policy).Handle(ctx, ordersquery.NearestApproverQuery{
		TenantID: ask.TenantID, Kind: kind, Value: ask.Value, Requester: ask.Requester, RequesterRank: ask.RequesterRank,
	})
	return membership.ID(to), err
}

// rankedHolders converts Identity's holders to Orders', keeping those whose rank may hold the
// approving permission (the first of the permissions asked).
type rankedHolders struct{ from RankedHolders }

func (r rankedHolders) ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]ordersquery.RankedHolder, error) {
	got, err := r.from.ActiveHoldersWithRank(ctx, tenantID, permissions)
	if err != nil {
		return nil, err
	}
	out := make([]ordersquery.RankedHolder, 0, len(got))
	for _, h := range got {
		if authority.MayHoldAt(authority.Rank(h.Rank), permissions[0]) {
			out = append(out, ordersquery.RankedHolder{ID: h.ID, Rank: h.Rank})
		}
	}
	return out, nil
}
