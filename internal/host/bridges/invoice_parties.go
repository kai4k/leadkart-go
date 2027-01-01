package bridges

import (
	"context"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// InvoiceParties answers what an invoice freezes about its two parties from Identity (the company and its
// drug licences), Company Settings (what it prints) and CRM (the lead).
type InvoiceParties struct {
	Company  identityquery.CompanyProfileHandler
	Licences identityquery.ValidLicencesHandler
	Settings companysettingsquery.PrintSettingsHandler
	Leads    crmquery.LeadPartyHandler
}

var _ orderscommand.InvoicePartiesReader = InvoiceParties{}

// SellerBlock answers the company as it prints itself, with the licences in force on day.
func (b InvoiceParties) SellerBlock(ctx context.Context, tenantID tenancy.ID, day time.Time) (invoice.Seller, error) {
	c, err := b.Company.Handle(ctx, identityquery.CompanyProfileQuery{TenantID: tenantID})
	if err != nil {
		return invoice.Seller{}, err
	}
	licences, err := b.Licences.Handle(ctx, identityquery.ValidLicencesQuery{TenantID: tenantID, Day: day})
	if err != nil {
		return invoice.Seller{}, err
	}
	p, err := b.Settings.Handle(ctx, companysettingsquery.PrintSettingsQuery{TenantID: tenantID})
	if err != nil {
		return invoice.Seller{}, err
	}
	out := invoice.Seller{
		LegalName: c.LegalName, DisplayName: c.DisplayName, Street: c.Street, City: c.City, District: c.District,
		Pincode: c.Pincode, StateCode: c.StateCode, GSTIN: c.GSTIN, PAN: c.PAN,
		Phone: p.Fields.Phone, Email: p.Fields.Email, Website: p.Fields.Website,
		LogoFileID: p.Fields.LogoFileID, SignatureFileID: p.Fields.SignatureFileID,
		SignatoryName: p.Fields.SignatoryName, SignatoryTitle: p.Fields.SignatoryTitle,
	}
	for _, l := range licences {
		out.Licences = append(out.Licences, invoice.Licence{Forms: l.Forms, Number: l.Number, ValidTo: l.ValidTo})
	}
	return out, nil
}

// BuyerBlock answers the customer lead as recorded.
func (b InvoiceParties) BuyerBlock(ctx context.Context, tenantID tenancy.ID, leadID string) (invoice.Buyer, error) {
	v, err := b.Leads.Handle(ctx, crmquery.LeadPartyQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	if err != nil {
		return invoice.Buyer{}, err
	}
	return invoice.Buyer{
		LeadID: leadID, Name: v.Name, GSTIN: v.GSTIN, ContactPerson: v.ContactPerson, PhoneE164: v.PhoneE164, Email: v.Email,
		AddressLine1: v.AddressLine1, AddressLine2: v.AddressLine2, City: v.City, District: v.District, Pincode: v.Pincode,
		StateCode: v.StateCode, PAN: v.PAN, DrugLicenceNumbers: v.DrugLicenceNumbers,
	}, nil
}

// PrintTerms answers how the company asks to be paid and on what terms.
func (b InvoiceParties) PrintTerms(ctx context.Context, tenantID tenancy.ID) (invoice.Payment, invoice.Terms, error) {
	v, err := b.Settings.Handle(ctx, companysettingsquery.PrintSettingsQuery{TenantID: tenantID})
	if err != nil {
		return invoice.Payment{}, invoice.Terms{}, err
	}
	f := v.Fields
	pay := invoice.Payment{UPIID: f.UPIID, ShowUPIQR: f.ShowUPIQR}
	if v.Bank != nil {
		pay.Bank = &invoice.Bank{
			Name: v.Bank.Name, Bank: v.Bank.Bank, Branch: v.Bank.Branch, IFSC: v.Bank.IFSC, AccountNumber: v.Bank.AccountNumber,
		}
	}
	return pay, invoice.Terms{InvoiceTerms: f.InvoiceTerms, Declaration: f.Declaration, Jurisdiction: f.Jurisdiction}, nil
}

// PurchaseSeller answers Purchase with the same company block an invoice freezes.
type PurchaseSeller struct{ Parties InvoiceParties }

var _ purchasecommand.SellerReader = PurchaseSeller{}

// Seller answers the company as it prints itself, with the licences in force on day.
func (b PurchaseSeller) Seller(ctx context.Context, tenantID tenancy.ID, day time.Time) (company.Seller, error) {
	s, err := b.Parties.SellerBlock(ctx, tenantID, day)
	if err != nil {
		return company.Seller{}, err
	}
	out := company.Seller{
		LegalName: s.LegalName, DisplayName: s.DisplayName, Street: s.Street, City: s.City, District: s.District,
		Pincode: s.Pincode, StateCode: s.StateCode, GSTIN: s.GSTIN, PAN: s.PAN,
		Phone: s.Phone, Email: s.Email, Website: s.Website,
		LogoFileID: s.LogoFileID, SignatureFileID: s.SignatureFileID,
		SignatoryName: s.SignatoryName, SignatoryTitle: s.SignatoryTitle,
	}
	for _, l := range s.Licences {
		out.Licences = append(out.Licences, company.Licence(l))
	}
	return out, nil
}
