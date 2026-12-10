package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// CustomerLeads binds Orders' view of CRM in a customer_accounts import (orderscommand.CustomerLeads)
// to CRM's handlers. The chunk's transaction is Orders' (ADR 0072, 0081): the leads land first, then
// their accounts, and both commit or roll back with the chunk's ledger steps. AddImported fails closed
// with [pg.ErrNoActiveTx] without one (a lead committed apart from its account would outlive a
// rollback of it).
type CustomerLeads struct {
	Phones crmquery.LeadsByPhoneHandler
	Import crmcommand.ImportCustomerLeadsHandler
}

var _ orderscommand.CustomerLeads = CustomerLeads{}

// PhonesTaken answers phone → the oldest lead holding it (purchased leads included), through the
// transaction on ctx when there is one.
func (b CustomerLeads) PhonesTaken(ctx context.Context, tenantID tenant.ID, phones []string) (map[string]string, error) {
	return b.Phones.Handle(ctx, crmquery.LeadsByPhoneQuery{TenantID: tenantID, Phones: phones})
}

// AddImported lands the chunk's customers as converted leads of source imported; a phone another lead
// holds is orderscommand.ErrCustomerPhoneTaken.
func (b CustomerLeads) AddImported(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, leads []orderscommand.ImportedCustomer) error {
	if err := pg.RequireTx(ctx); err != nil {
		return err
	}
	return b.addImported(ctx, tenantID, actor, importID, leads)
}

// addImported is AddImported once the transaction is known to be there.
func (b CustomerLeads) addImported(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, leads []orderscommand.ImportedCustomer) error {
	if len(leads) == 0 {
		return nil
	}
	cmd := crmcommand.ImportCustomerLeadsCommand{TenantID: tenantID, ImportID: importID,
		OperatorPersonID: actor.OperatorPersonID, Leads: make([]crmcommand.ImportedLead, 0, len(leads))}
	if actor.MembershipID != uuid.Nil {
		cmd.CreatedByMembershipID = actor.MembershipID.String()
	}
	for _, l := range leads {
		cmd.Leads = append(cmd.Leads, crmcommand.ImportedLead{ID: crmlead.ID(l.LeadID), Profile: LeadProfile(l.Profile)})
	}
	err := b.Import.Handle(ctx, cmd)
	if errors.Is(err, crmlead.ErrPhoneTaken) {
		return fmt.Errorf("%w: %w", orderscommand.ErrCustomerPhoneTaken, err)
	}
	return err
}

// LeadProfile is an imported customer's profile as CRM keeps it: GST and drug licence held when their
// numbers are, the PAN and email in the extra profile.
func LeadProfile(p orderscommand.CustomerProfile) crmlead.Profile {
	return crmlead.Profile{
		ContactName: p.Name, PhoneE164: p.Phone, City: p.City, District: p.District, StateCode: p.StateCode,
		Pincode: p.Pincode, BusinessType: crmlead.BusinessType(p.BusinessType), MedicineSystem: crmlead.MedicineSystem(p.MedicineSystem),
		HasDrugLicence: p.DrugLicenceNumbers != "", HasGst: p.GSTIN != "", GSTIN: p.GSTIN,
		AddressLine1: p.AddressLine1, AddressLine2: p.AddressLine2, DrugLicenceNumbers: p.DrugLicenceNumbers,
		ContactPerson: p.ContactPerson,
		Extra:         crmlead.ExtraProfile{PanNumber: p.PAN, HasPan: p.PAN != "", Email: p.Email},
	}
}
