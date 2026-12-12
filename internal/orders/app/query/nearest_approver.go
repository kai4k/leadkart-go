package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// RankedHolder is an active member who may hold a permission, with their rank.
type RankedHolder struct {
	ID   membership.ID
	Rank int
}

// HolderReader reads the active members holding any of the permissions (tenant.admin implies the
// approving permission in the holder's own company), with their rank. No rank filter is needed here: the
// tier bound is Orders' own rule ([approval.NearestApprover] only picks a holder above the requester and
// within the kind's limits) and the decision is re-checked by MayDecide when it is taken; the answer only
// picks who is notified. The composition root binds it to Identity's query.
type HolderReader interface {
	ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]RankedHolder, error)
}

// AncestorReader walks the reporting tree up from a member. The composition root binds it to Identity's
// query.
type AncestorReader interface {
	// Ancestors returns the managers above a member, nearest first, inactive and left ones included.
	Ancestors(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// NearestApproverQuery asks who a new request is told to.
type NearestApproverQuery struct {
	TenantID      tenant.ID
	Kind          approval.Kind
	Value         int64
	Requester     membership.ID
	RequesterRank int
}

// NearestApproverHandler names the member a new approval request goes to (design 2026-11-29 §4.3):
// the choice is the approval domain's rule, [approval.NearestApprover]; this handler reads its three
// facts: the requester's ancestors (one walk up), the active holders of the kind's approving
// permission with their ranks, and the company's limits. Three reads per request, whatever the
// tree's depth.
type NearestApproverHandler struct {
	holders   HolderReader
	ancestors AncestorReader
	policy    PolicyReader
}

// NewNearestApproverHandler wires the handler.
func NewNearestApproverHandler(holders HolderReader, ancestors AncestorReader, policy PolicyReader) NearestApproverHandler {
	if holders == nil || ancestors == nil || policy == nil {
		panic("query: NewNearestApproverHandler holders, ancestors and policy required")
	}
	return NearestApproverHandler{holders: holders, ancestors: ancestors, policy: policy}
}

// Handle returns the id of the member to tell, or "" when nobody may decide the request.
func (h NearestApproverHandler) Handle(ctx context.Context, q NearestApproverQuery) (string, error) {
	p := permission.IdentityPermissions.Orders
	var perm string
	switch q.Kind {
	case approval.KindDiscount:
		perm = p.Discounts.Approve
	case approval.KindWriteOff:
		perm = p.WriteOffs.Approve
	default:
		return "", fmt.Errorf("orders nearest_approver: kind %q: %w", q.Kind, approval.ErrInvalid)
	}
	holders, err := h.holders.ActiveHoldersWithRank(ctx, q.TenantID, []string{perm, permission.IdentityPermissions.Meta.TenantAdmin})
	if err != nil {
		return "", fmt.Errorf("orders nearest_approver: holders: %w", err)
	}
	ranked := make(map[membership.ID]int, len(holders))
	admins := make([]approval.Candidate, 0, len(holders))
	for _, hd := range holders {
		ranked[hd.ID] = hd.Rank
		admins = append(admins, approval.Candidate{MembershipID: hd.ID, Rank: hd.Rank})
	}
	up, err := h.ancestors.Ancestors(ctx, tenancy.ID(q.TenantID), q.Requester.String())
	if err != nil {
		return "", fmt.Errorf("orders nearest_approver: ancestors: %w", err)
	}
	chain := make([]approval.Candidate, 0, len(up))
	for _, n := range up {
		if rank, ok := ranked[membership.ID(n.ID)]; ok {
			chain = append(chain, approval.Candidate{MembershipID: membership.ID(n.ID), Rank: rank})
		}
	}
	pol, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return "", fmt.Errorf("orders nearest_approver: policy: %w", err)
	}
	to, _ := approval.NearestApprover(pol.Policy, q.Kind, q.Value, q.Requester, q.RequesterRank, chain, admins)
	return to.String(), nil
}
