package leadscope

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TaskTargets is THE rule of whom a member may give a task to (ADR 0076 W5): themselves, anyone
// under them, and colleagues with the same manager (none without a manager); anyone when the
// caller is not limited. Check a target with [Scope.MayAssignTo]: left members are refused.
func TaskTargets[T interface {
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
	Ancestors(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}](ctx context.Context, tree T, tenantID tenancy.ID, membershipID string, anyone bool) (Scope, error) {
	if anyone {
		return All(), nil
	}
	self, ok := canonicalUUID(membershipID)
	if !ok {
		return Scope{}, nil
	}
	if any(tree) == nil {
		return Scope{}, errors.New("leadscope: task targets need a reporting tree")
	}
	nodes, err := tree.Subtree(ctx, tenantID, self)
	if err != nil {
		return Scope{}, fmt.Errorf("leadscope: list team: %w", err)
	}
	above, err := tree.Ancestors(ctx, tenantID, self)
	if err != nil {
		return Scope{}, fmt.Errorf("leadscope: find manager: %w", err)
	}
	for _, manager := range above {
		if manager.Depth != 1 {
			continue
		}
		under, err := tree.Subtree(ctx, tenantID, manager.ID)
		if err != nil {
			return Scope{}, fmt.Errorf("leadscope: list colleagues: %w", err)
		}
		for _, n := range under {
			if n.Depth == 1 {
				nodes = append(nodes, n)
			}
		}
	}
	return Resolve(Input{MembershipID: self, Team: true}, nodes), nil
}
