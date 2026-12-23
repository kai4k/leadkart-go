package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ReceivableAlertRecipientResolver names who is told about a customer's money: accounts (the people
// who move due dates and reconcile cheques) and the member who owns the customer lead, since the
// field rep is usually the one who collects in PCD. Notifications cannot read the identity or CRM
// schemas, so the composition root binds this to those reads (the stock alert precedent).
type ReceivableAlertRecipientResolver interface {
	// AccountsRecipients is the memberships that hold the receivables permissions in the company.
	AccountsRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
	// LeadOwner is the member the customer lead is assigned to; ok is false when it is unassigned
	// or unknown (nobody to tell then).
	LeadOwner(ctx context.Context, tenantID tenancy.ID, leadID string) (owner memberid.ID, ok bool, err error)
}
