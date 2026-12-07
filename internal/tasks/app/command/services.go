package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MembershipReader is the lightweight "does this membership exist and
// still belong to this tenant" probe (Active or Inactive, not Left: a task may be assigned to an
// inactive member, same rule as leads, ADR 0079) used by Reassign + CreateWorkItem.
type MembershipReader interface {
	ExistsCurrentInTenant(ctx context.Context, tenantID tenant.ID, membershipID string) (bool, error)
}
