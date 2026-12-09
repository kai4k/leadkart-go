package supplier

import "github.com/leadkart/leadkart-go/internal/common/completeness"

// The field codes of the supplier gaps, in the order [Supplier.MissingFields] lists them.
const (
	FieldDrugLicence = "drug_licence"
	FieldMfgLicence  = "mfg_licence"
)

// GapFields is every field a supplier may miss, in the order [Supplier.MissingFields] lists them.
func GapFields() []string { return []string{FieldDrugLicence, FieldMfgLicence} }

// Presence is what a supplier's gaps are judged on: its kind and licences. A read model that holds
// the row (not the aggregate) judges its gaps with it, by the one rule.
type Presence struct {
	Kind                    Kind
	DrugLicence, MfgLicence string
}

// MissingFields is the gaps of the supplier, in [GapFields] order: only a manufacturer misses its
// licences (they are stamped on every batch it supplies); they block nothing.
func (p Presence) MissingFields() []completeness.Gap {
	if p.Kind != KindManufacturer {
		return nil
	}
	var gaps []completeness.Gap
	if p.DrugLicence == "" {
		gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, FieldDrugLicence))
	}
	if p.MfgLicence == "" {
		gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, FieldMfgLicence))
	}
	return gaps
}

// MissingFields is the supplier's gaps (computed, never stored), each with what it blocks.
func (s *Supplier) MissingFields() []completeness.Gap {
	return Presence{Kind: s.d.Kind, DrugLicence: s.d.DrugLicence, MfgLicence: s.d.MfgLicence}.MissingFields()
}
