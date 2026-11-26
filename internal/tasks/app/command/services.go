package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MembershipReader is the lightweight "does this membership exist +
// active in this tenant" probe used by Reassign + CreateWorkItem.
type MembershipReader interface {
	ExistsActiveInTenant(ctx context.Context, tenantID tenant.ID, membershipID string) (bool, error)
}
