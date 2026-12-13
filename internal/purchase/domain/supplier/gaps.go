package supplier

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// The field codes of the supplier licence gaps, in the order [Supplier.MissingFields] lists them
// (after [FieldState]).
const (
	FieldDrugLicence = "drug_licence"
	FieldMfgLicence  = "mfg_licence"
)

// GapFields is every field a supplier may miss, in the order [Supplier.MissingFields] lists them: its
// state (an imported supplier with neither a GSTIN nor a State, owner 2026-12-14), then the licences.
func GapFields() []string { return []string{FieldState, FieldDrugLicence, FieldMfgLicence} }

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

// Presence is what a supplier's gaps are judged on: its state, kind and licences. A read model that
// holds the row (not the aggregate) judges its gaps with it, by the one rule.
type Presence struct {
	Kind                    Kind
	StateCode               string
	DrugLicence, MfgLicence string
}

// MissingFields is the gaps of the supplier, in [GapFields] order: its state when it has none (it blocks
// purchasing: a bill takes its tax heads from it), then a licence its kind holds ([licencesByKind]) and
// it lacks (each blocks receiving goods from it).
func (p Presence) MissingFields() []completeness.Gap {
	var gaps []completeness.Gap
	if p.StateCode == "" {
		gaps = append(gaps, completeness.GapOf(completeness.KindSupplier, FieldState))
	}
	return append(gaps, p.licenceGaps()...)
}

// licenceGaps is the licences the kind holds and the supplier lacks, in [GapFields] order.
func (p Presence) licenceGaps() []completeness.Gap {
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
	return Presence{Kind: d.Kind, StateCode: d.StateCode, DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence}
}

// MissingFields is the supplier's gaps (computed, never stored), each with what it blocks.
func (s *Supplier) MissingFields() []completeness.Gap {
	return presenceOf(s.d).MissingFields()
}

// RequireLicencesToReceive is nil when the supplier holds every licence its kind needs, else the
// [*completeness.MissingError] of the first it lacks (action receiving_goods). Whether the kind may
// deliver a medicine at all is [Kind.SuppliesMedicine]. A missing state does not stop a receipt.
func (s *Supplier) RequireLicencesToReceive() error {
	gaps := presenceOf(s.d).licenceGaps()
	if len(gaps) == 0 {
		return nil
	}
	return s.missing(gaps[0].Field, completeness.ActionReceivingGoods)
}

// RequireStateToPurchase is nil when the supplier has its state, else the [*completeness.MissingError]
// naming it (action purchasing): a bill, a debit note and a job-work challan take the place of supply
// from it, so none is made until a person sets it.
func (s *Supplier) RequireStateToPurchase() error {
	if s.d.StateCode != "" {
		return nil
	}
	return s.missing(FieldState, completeness.ActionPurchasing)
}

func (s *Supplier) missing(field string, action completeness.Action) *completeness.MissingError {
	return &completeness.MissingError{Kind: completeness.KindSupplier, RecordID: s.id.String(), RecordName: s.d.Name,
		Field: field, Action: action}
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
