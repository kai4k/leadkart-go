package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RoleHolderCounter is the consumer-side port of the holder count: for ONE tenant, how many ACTIVE
// members hold each role, in a single grouped read. A role nobody holds is absent from the map.
type RoleHolderCounter interface {
	CountActiveHolders(ctx context.Context, tenantID tenant.ID) (map[role.ID]int, error)
}

// CountRoleHoldersHandler answers "how many members hold each role" for the roles read (C4-1). The
// route decides who may see the number (the roster rule, identity.users.view); the handler only counts.
type CountRoleHoldersHandler struct{ counter RoleHolderCounter }

// NewCountRoleHoldersHandler wires the handler.
func NewCountRoleHoldersHandler(c RoleHolderCounter) CountRoleHoldersHandler {
	if c == nil {
		panic("query: NewCountRoleHoldersHandler counter required")
	}
	return CountRoleHoldersHandler{counter: c}
}

// Handle returns the active holders per role of the tenant, one read whatever the number of roles.
func (h CountRoleHoldersHandler) Handle(ctx context.Context, tenantID tenant.ID) (map[role.ID]int, error) {
	if tenantID.IsZero() {
		return nil, errors.New("count_role_holders: tenant id required")
	}
	counts, err := h.counter.CountActiveHolders(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("count_role_holders: %w", err)
	}
	return counts, nil
}
