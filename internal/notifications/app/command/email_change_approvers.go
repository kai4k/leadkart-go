package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// EmailChangeApproverResolver names who is told that a new email-change request waits for a
// decision (ADR 0078, review ACR-I4). Notifications cannot read the identity schema, so the
// composition root binds this to Identity reads (the approver resolver precedent).
type EmailChangeApproverResolver interface {
	// CompanyEmailChangeApprovers are the members of the company who may decide the request of
	// requester (rank requesterRank): the active Administrator-tier members who may change a
	// member's sign-in and strictly outrank them, never the requester; in LeadKart's own
	// tenant only its super users (re-review RR-M3).
	CompanyEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID, requesterRank int) ([]membership.ID, error)
	// StaffEmailChangeApprovers are LeadKart staff who decide the request requester made in
	// tenantID: the platform tenant and its active members who may (only its super users when
	// the requester is staff themself, re-review RR-M3).
	StaffEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID) (tenant.ID, []membership.ID, error)
}
