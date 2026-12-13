package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HolderReader is the read model of the Active members of a company whose roles grant any of a
// set of permissions (or are super-admin roles).
type HolderReader interface {
	ActiveMembershipsHoldingAny(ctx context.Context, tenantID tenant.ID, permissions []string) ([]membership.ID, error)
}

// ActiveHoldersOfQuery asks for the Active holders of any of Permissions.
type ActiveHoldersOfQuery struct {
	TenantID    tenant.ID
	Permissions []string
}

// ActiveHoldersOfHandler serves the alert recipients (stock, receivables, purchase) and the sales
// targets the members who hold a permission; Identity owns roles and overrides.
type ActiveHoldersOfHandler struct{ holders HolderReader }

// NewActiveHoldersOfHandler wires the handler.
func NewActiveHoldersOfHandler(r HolderReader) ActiveHoldersOfHandler {
	if r == nil {
		panic("query: NewActiveHoldersOfHandler holders required")
	}
	return ActiveHoldersOfHandler{holders: r}
}

// Handle answers the membership ids of the Active members holding any of the permissions.
func (h ActiveHoldersOfHandler) Handle(ctx context.Context, q ActiveHoldersOfQuery) ([]string, error) {
	if q.TenantID.IsZero() || len(q.Permissions) == 0 {
		return nil, errors.New("active_holders_of: tenant id and permissions required")
	}
	out, err := h.holders.ActiveMembershipsHoldingAny(ctx, q.TenantID, q.Permissions)
	if err != nil {
		return nil, fmt.Errorf("active_holders_of: %w", err)
	}
	ids := make([]string, len(out))
	for i, id := range out {
		ids[i] = id.String()
	}
	return ids, nil
}
