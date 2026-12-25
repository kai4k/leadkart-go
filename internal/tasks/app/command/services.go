package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MembershipReader is the lightweight "does this membership exist and
// still belong to this tenant" probe (Active or Inactive, not Left: a task may be assigned to an
// inactive member, same rule as leads, ADR 0079) used by Reassign + CreateWorkItem.
type MembershipReader interface {
	ExistsCurrentInTenant(ctx context.Context, tenantID tenancy.ID, membershipID string) (bool, error)
	// ManagerOf returns the member's current direct manager, "" if there is none.
	ManagerOf(ctx context.Context, tenantID tenancy.ID, membershipID string) (string, error)
}
