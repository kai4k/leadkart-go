package tenant

import "github.com/leadkart/leadkart-go/internal/common/completeness"

// The field codes of a company's gaps, in the order [Tenant.MissingFields] lists them.
const (
	FieldGSTIN       = "gstin"
	FieldState       = "state"
	FieldPAN         = "pan"
	FieldDrugLicence = "drug_licence"
	FieldPhone       = "phone"
	FieldAddress     = "address"
)

// MissingFields is the company's gaps (computed, never stored), each with what it blocks (spec,
// "The company profile follows the same rule"): a company may be created with only its name, slug and
// admin, and its statutory and contact sections stay optional. The state is the admin-contact
// address's state code; invoicing needs it and the GSTIN.
// Drug licences are their own aggregate, so the caller says whether one is in force today.
func (t *Tenant) MissingFields(hasValidLicence bool) []completeness.Gap {
	s, c := t.statutory, t.adminContact
	var gaps []completeness.Gap
	for _, f := range []struct {
		field   string
		missing bool
	}{
		{FieldGSTIN, s.GST().IsZero()},
		{FieldState, c.Address().StateCode() == ""},
		{FieldPAN, s.PAN().IsZero()},
		{FieldDrugLicence, !hasValidLicence},
		{FieldPhone, c.Phone().IsZero()},
		{FieldAddress, c.Address().IsZero()},
	} {
		if f.missing {
			gaps = append(gaps, completeness.GapOf(completeness.KindCompany, f.field))
		}
	}
	return gaps
}
