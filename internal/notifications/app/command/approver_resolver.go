package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ApprovalAsk is a discount or write-off approval request as the resolver needs it: whose it is,
// their rank, and what they ask (basis points for a discount, paise for a write-off).
type ApprovalAsk struct {
	TenantID      tenancy.ID
	Kind          string // discount | write_off
	Requester     memberid.ID
	RequesterRank int
	Value         int64
}

// ApproverResolver names the one member a new approval request is sent to: the nearest member
// above the requester in the reporting chain who may decide it (approvals design 2026-11-29 §4.3),
// "" when nobody may. Notifications cannot read the identity schema, the reporting tree or the
// company's limits, so the composition root binds this to those reads (the stock alert
// recipients precedent).
type ApproverResolver interface {
	NearestApprover(ctx context.Context, ask ApprovalAsk) (memberid.ID, error)
}
