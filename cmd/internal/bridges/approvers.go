package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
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

// Approvers binds the Notifications port of the nearest approver to three reads: the requester's
// ancestors in the reporting tree (one walk up), the active holders of the kind's approving
// permission with their ranks (one Identity read), and the company's limits (Orders' replica of
// the commerce policy). The choice itself is Orders' decide rule (decide.NearestApprover). Three
// reads per request, whatever the tree's depth.
type Approvers struct {
	Tree    AncestorReader
	Holders RankedHolders
	Policy  decide.PolicyReader
}

var _ notificationscommand.ApproverResolver = Approvers{}

// NearestApprover satisfies [notificationscommand.ApproverResolver].
func (b Approvers) NearestApprover(ctx context.Context, ask notificationscommand.ApprovalAsk) (membership.ID, error) {
	kind, err := approval.ParseKind(ask.Kind)
	if err != nil {
		return "", fmt.Errorf("approvers: %w", err)
	}
	p := permission.IdentityPermissions.Orders
	perm := p.Discounts.Approve
	if kind == approval.KindWriteOff {
		perm = p.WriteOffs.Approve
	}
	// Who may decide holds the approving permission, or tenant.admin (which implies it in the
	// holder's own company, as authn.Satisfies reads it), at a rank that may hold it.
	holders, err := b.Holders.ActiveHoldersWithRank(ctx, ask.TenantID, []string{perm, permission.IdentityPermissions.Meta.TenantAdmin})
	if err != nil {
		return "", fmt.Errorf("approvers: holders: %w", err)
	}
	ranked := make(map[membership.ID]int, len(holders))
	admins := []decide.Candidate{}
	for _, h := range holders {
		if !authority.MayHoldAt(authority.Rank(h.Rank), perm) {
			continue
		}
		ranked[h.ID] = h.Rank
		admins = append(admins, decide.Candidate{MembershipID: h.ID, Rank: h.Rank})
	}
	up, err := b.Tree.Ancestors(ctx, tenancy.ID(ask.TenantID), ask.Requester.String())
	if err != nil {
		return "", fmt.Errorf("approvers: ancestors: %w", err)
	}
	chain := []decide.Candidate{}
	for _, n := range up {
		if rank, ok := ranked[membership.ID(n.ID)]; ok {
			chain = append(chain, decide.Candidate{MembershipID: membership.ID(n.ID), Rank: rank})
		}
	}
	pol, err := b.Policy.ReadPolicy(ctx, ask.TenantID)
	if err != nil {
		return "", fmt.Errorf("approvers: policy: %w", err)
	}
	to, _ := decide.NearestApprover(pol.Policy, kind, ask.Value, ask.Requester, ask.RequesterRank, chain, admins)
	return to, nil
}
