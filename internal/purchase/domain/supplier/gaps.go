package supplier

import "github.com/leadkart/leadkart-go/internal/common/completeness"

// The field codes of the supplier gaps, in the order [Supplier.MissingFields] lists them.
const (
	FieldDrugLicence = "drug_licence"
	FieldMfgLicence  = "mfg_licence"
)

// GapFields is every field a supplier may miss, in the order [Supplier.MissingFields] lists them.
func GapFields() []string { return []string{FieldDrugLicence, FieldMfgLicence} }

// NeedsDrugLicence reports whether a supplier of kind k sells medicines under its own drug (sale)
// licence: a manufacturer and a trading supplier (the Indian drug-trade norm, controller ruling c2).
func (k Kind) NeedsDrugLicence() bool { return k == KindManufacturer || k == KindSupplier }

// NeedsMfgLicence reports whether a supplier of kind k holds a manufacturing licence: a manufacturer.
func (k Kind) NeedsMfgLicence() bool { return k == KindManufacturer }

// Presence is what a supplier's gaps are judged on: its kind and licences. A read model that holds
// the row (not the aggregate) judges its gaps with it, by the one rule.
type Presence struct {
	Kind                    Kind
	DrugLicence, MfgLicence string
}

// MissingFields is the gaps of the supplier, in [GapFields] order: a licence its kind needs and it
// lacks. Each blocks receiving goods from it.
func (p Presence) MissingFields() []completeness.Gap {
	var gaps []completeness.Gap
	if p.Kind.NeedsDrugLicence() && p.DrugLicence == "" {
		gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, FieldDrugLicence))
	}
	if p.Kind.NeedsMfgLicence() && p.MfgLicence == "" {
		gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, FieldMfgLicence))
	}
	return gaps
}

// MissingFields is the supplier's gaps (computed, never stored), each with what it blocks.
func (s *Supplier) MissingFields() []completeness.Gap {
	return s.presence().MissingFields()
}

func (s *Supplier) presence() Presence {
	return Presence{Kind: s.d.Kind, DrugLicence: s.d.DrugLicence, MfgLicence: s.d.MfgLicence}
}

// RequireLicencesToReceive is nil when the supplier may deliver a medicine, else the
// [*completeness.MissingError] of the first licence it lacks (action receiving_goods): every kind
// needs a drug licence to sell a medicine, and a manufacturer its manufacturing licence too.
func (s *Supplier) RequireLicencesToReceive() error {
	field := s.licenceMissingToReceive()
	if field == "" {
		return nil
	}
	return &completeness.MissingError{Kind: completeness.KindSupplier, RecordID: s.id.String(), RecordName: s.d.Name,
		Field: field, Action: completeness.ActionReceivingGoods}
}

// licenceMissingToReceive is the first licence a medicine delivery needs and the supplier lacks; "" when none.
func (s *Supplier) licenceMissingToReceive() string {
	switch {
	case s.d.DrugLicence == "":
		return FieldDrugLicence
	case s.d.Kind.NeedsMfgLicence() && s.d.MfgLicence == "":
		return FieldMfgLicence
	}
	return ""
}
