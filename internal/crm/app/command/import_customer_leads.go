package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportedLead is one customer of a workbook import chunk: the id the importing module minted (it
// links its own record to the lead) and the customer's profile, already normalised.
type ImportedLead struct {
	ID      crmlead.ID
	Profile crmlead.Profile
}

// ImportCustomerLeadsCommand lands the customers of one customer_accounts chunk (ADR 0081) as CRM
// leads. The author is exactly one of CreatedByMembershipID (a member importing) and
// OperatorPersonID (LeadKart staff inside operator scope; preflight H1).
type ImportCustomerLeadsCommand struct {
	TenantID              tenant.ID
	ImportID              string
	CreatedByMembershipID string
	OperatorPersonID      uuid.UUID
	Leads                 []ImportedLead
}

// ImportCustomerLeadsHandler writes a chunk's customers ([crmlead.NewImported], one multi-row
// AddMany). It joins the transaction on ctx (the chunk's, opened by Orders and carried through the
// composition-root bridge, which refuses to run without one): the leads and their credit accounts
// commit or roll back together. It emits no event, so no follow-up task is opened for them (an
// imported customer is converted already, not a sale to chase).
type ImportCustomerLeadsHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewImportCustomerLeadsHandler wires the handler. now defaults to time.Now.
func NewImportCustomerLeadsHandler(leads crmlead.Repository, now func() time.Time) ImportCustomerLeadsHandler {
	if leads == nil {
		panic("command: NewImportCustomerLeadsHandler leads repository required")
	}
	if now == nil {
		now = time.Now
	}
	return ImportCustomerLeadsHandler{leads: leads, now: now}
}

// Handle builds every lead, then adds them all, or none: a lead the rules refuse is
// [crmlead.ErrInvalid] and a phone another lead holds is [crmlead.ErrPhoneTaken] (both wrapped).
func (h ImportCustomerLeadsHandler) Handle(ctx context.Context, cmd ImportCustomerLeadsCommand) error {
	if len(cmd.Leads) == 0 {
		return nil
	}
	at := h.now().UTC()
	ls := make([]*crmlead.CrmLead, 0, len(cmd.Leads))
	for _, in := range cmd.Leads {
		l, err := crmlead.NewImported(in.ID, cmd.TenantID, in.Profile, cmd.ImportID, cmd.CreatedByMembershipID, cmd.OperatorPersonID, at)
		if err != nil {
			return fmt.Errorf("crm: import customer %s: %w", in.ID, err)
		}
		ls = append(ls, l)
	}
	if err := h.leads.AddMany(ctx, cmd.TenantID, ls); err != nil {
		return fmt.Errorf("crm: import customers: %w", err)
	}
	return nil
}
