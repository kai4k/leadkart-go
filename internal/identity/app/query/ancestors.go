package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AncestorReader is the read model of the reporting tree upward from a member: the managers above
// them, nearest first, Inactive and Left ones included (the reporting-tree adapter).
type AncestorReader interface {
	Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error)
}

// AncestorsQuery asks for the managers above MemberID.
type AncestorsQuery struct {
	TenantID tenant.ID
	MemberID membership.ID
}

// AncestorsHandler serves Orders the chain above a requester (the nearest approver is its rule);
// Identity owns the reporting tree.
type AncestorsHandler struct{ tree AncestorReader }

// NewAncestorsHandler wires the handler.
func NewAncestorsHandler(r AncestorReader) AncestorsHandler {
	if r == nil {
		panic("query: NewAncestorsHandler tree required")
	}
	return AncestorsHandler{tree: r}
}

// Handle answers the managers above the member, nearest first.
func (h AncestorsHandler) Handle(ctx context.Context, q AncestorsQuery) ([]hierarchy.Node, error) {
	if q.TenantID.IsZero() || q.MemberID.IsZero() {
		return nil, errors.New("ancestors: tenant id and member id required")
	}
	nodes, err := h.tree.Ancestors(ctx, tenancy.ID(q.TenantID.String()), q.MemberID.String())
	if err != nil {
		return nil, fmt.Errorf("ancestors: %w", err)
	}
	return nodes, nil
}
