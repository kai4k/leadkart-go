package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ApprovalAsk is a discount or write-off approval request as the resolver needs it: whose it is,
// their rank, and what they ask (basis points for a discount, paise for a write-off).
type ApprovalAsk struct {
	TenantID      tenant.ID
	Kind          string // discount | write_off
	Requester     membership.ID
	RequesterRank int
	Value         int64
}

// ApproverResolver names the one member a new approval request is sent to: the nearest member
// above the requester in the reporting chain who may decide it (approvals design 2026-11-29 §4.3),
// "" when nobody may. Notifications cannot read the identity schema, the reporting tree or the
// company's limits, so the composition root binds this to those reads (the stock alert
// recipients precedent).
type ApproverResolver interface {
	NearestApprover(ctx context.Context, ask ApprovalAsk) (membership.ID, error)
}
