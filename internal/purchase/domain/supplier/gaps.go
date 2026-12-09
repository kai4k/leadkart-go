package supplier

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// The field codes of the supplier gaps, in the order [Supplier.MissingFields] lists them.
const (
	FieldDrugLicence = "drug_licence"
	FieldMfgLicence  = "mfg_licence"
)

// GapFields is every field a supplier may miss, in the order [Supplier.MissingFields] lists them.
func GapFields() []string { return []string{FieldDrugLicence, FieldMfgLicence} }

// licencesByKind is the one per-kind licence rule, in [GapFields] order: a manufacturer holds its drug
// (sale) and manufacturing licences, a trading supplier its drug licence (the Indian drug-trade norm,
// controller ruling c2); a packing or other supplier sells no medicine and holds none. The gaps
// ([Presence.MissingFields]), create and edit ([normaliseLicences]) all read it.
var licencesByKind = map[Kind][]string{
	KindManufacturer: {FieldDrugLicence, FieldMfgLicence},
	KindSupplier:     {FieldDrugLicence},
}

// SuppliesMedicine reports whether a supplier of kind k may deliver a medicine: a kind that sells
// under a drug licence. A packing or other supplier delivers packing material only.
func (k Kind) SuppliesMedicine() bool { return slices.Contains(licencesByKind[k], FieldDrugLicence) }

// Presence is what a supplier's gaps are judged on: its kind and licences. A read model that holds
// the row (not the aggregate) judges its gaps with it, by the one rule.
type Presence struct {
	Kind                    Kind
	DrugLicence, MfgLicence string
}

// MissingFields is the gaps of the supplier, in [GapFields] order: a licence its kind holds
// ([licencesByKind]) and it lacks. Each blocks receiving goods from it.
func (p Presence) MissingFields() []completeness.Gap {
	var gaps []completeness.Gap
	for _, field := range licencesByKind[p.Kind] {
		if p.licence(field) == "" {
			gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, field))
		}
	}
	return gaps
}

func (p Presence) licence(field string) string {
	if field == FieldMfgLicence {
		return p.MfgLicence
	}
	return p.DrugLicence
}

func presenceOf(d Details) Presence {
	return Presence{Kind: d.Kind, DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence}
}

// MissingFields is the supplier's gaps (computed, never stored), each with what it blocks.
func (s *Supplier) MissingFields() []completeness.Gap {
	return presenceOf(s.d).MissingFields()
}

// RequireLicencesToReceive is nil when the supplier holds every licence its kind needs, else the
// [*completeness.MissingError] of the first it lacks (action receiving_goods). Whether the kind may
// deliver a medicine at all is [Kind.SuppliesMedicine].
func (s *Supplier) RequireLicencesToReceive() error {
	gaps := s.MissingFields()
	if len(gaps) == 0 {
		return nil
	}
	return &completeness.MissingError{Kind: completeness.KindSupplier, RecordID: s.id.String(), RecordName: s.d.Name,
		Field: gaps[0].Field, Action: completeness.ActionReceivingGoods}
}

// BatchMaker is the maker a new batch of a medicine it delivers carries: a manufacturer is the maker of
// what it delivers (its name and manufacturing licence); any other supplier's receipt line names the
// maker printed on the batch (lineName, lineLicence).
func (s *Supplier) BatchMaker(lineName, lineLicence string) (name, licence string) {
	if s.d.Kind == KindManufacturer {
		return s.d.Name, s.d.MfgLicence
	}
	return lineName, lineLicence
}
