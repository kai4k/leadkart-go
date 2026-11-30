package quotation

import (
	"fmt"
	"regexp"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
)

// GST of the sales documents (PUR-I26). A quotation revision, the order made from it and the order's
// invoice print the same figures because they share one [TaxBasis], frozen with the revision and
// copied onto the order and the invoice, and one rule, [ComputeTotals], which is the buy side's
// common/gsttax: each head worked out on its own per line and rounded half up to the paisa, IGST
// between states, CGST + SGST within one, and the total rounded to the rupee with a round-off line
// where the company asks for it (invoice.round_off = nearest_rupee).

// stateCodeRE is a GST state code: the two digits that open a GSTIN.
var stateCodeRE = regexp.MustCompile(`^[0-9]{2}$`)

// TaxBasis is what a sale's GST depends on.
type TaxBasis struct {
	// CompanyState is the company's GST state code (the first two digits of its GSTIN); "" when the
	// company has no GSTIN.
	CompanyState string
	// PlaceOfSupply is the customer's GST state code: the state of the customer lead, else the
	// company's own (see [NewTaxBasis]); "" only when neither is known.
	PlaceOfSupply string
	// RoundOff rounds the document total to the rupee (the company's invoice.round_off).
	RoundOff bool
}

// NewTaxBasis is the basis of a sale by a company in companyState to a customer in customerState
// (both GST state codes, "" when unknown). The place of supply is the customer's state; a customer
// whose state is not recorded is taxed as a supply within the company's state (the destination of
// the goods is not known, so no IGST is charged on a guess).
func NewTaxBasis(companyState, customerState string, roundOff bool) (TaxBasis, error) {
	b := TaxBasis{CompanyState: companyState, PlaceOfSupply: customerState, RoundOff: roundOff}
	if b.PlaceOfSupply == "" {
		b.PlaceOfSupply = companyState
	}
	return b, b.Validate()
}

// Validate refuses a state code that is not two digits.
func (b TaxBasis) Validate() error {
	for name, code := range map[string]string{"company_state": b.CompanyState, "place_of_supply": b.PlaceOfSupply} {
		if code != "" && !stateCodeRE.MatchString(code) {
			return fmt.Errorf("%w: %s %q is not a GST state code", ErrInvalid, name, code)
		}
	}
	return nil
}

// Interstate reports whether the sale crosses a state line: both states known and different. A side
// that is not known is a supply within the state.
func (b TaxBasis) Interstate() bool {
	return b.CompanyState != "" && b.PlaceOfSupply != "" && b.CompanyState != b.PlaceOfSupply
}

// Totals is the money of a sales document, in paise.
type Totals struct {
	// SubtotalPaise is the taxable value: the sum of sale rate times quantity.
	SubtotalPaise int64
	// Tax is the GST by head, the sum of each line's heads.
	Tax gsttax.Split
	// RoundOffPaise takes subtotal plus tax to the rupee (-49..+50); 0 without round-off.
	RoundOffPaise int64
	// GrandTotalPaise is subtotal + tax + round-off: what the customer owes.
	GrandTotalPaise int64
}

// TaxPaise is the GST of the document, all heads.
func (t Totals) TaxPaise() int64 { return t.Tax.Total() }

// ComputeTotals works out the totals of items on basis. A line whose rate or value the tax rule does
// not accept (above the highest slab, or a value past its bound) is [ErrInvalid].
func ComputeTotals(items []LineItem, basis TaxBasis) (Totals, error) {
	var t Totals
	intrastate := !basis.Interstate()
	for i, it := range items {
		taxable := it.UnitSalePaise * int64(it.Quantity)
		s, err := gsttax.ComputeHeads(intrastate, taxable, int(it.GstRateBps))
		if err != nil {
			return Totals{}, fmt.Errorf("%w: item[%d]: %w", ErrInvalid, i, err)
		}
		t.SubtotalPaise += taxable
		t.Tax = t.Tax.Add(s)
	}
	total := t.SubtotalPaise + t.TaxPaise()
	if basis.RoundOff {
		t.RoundOffPaise = gsttax.RoundOff(total)
	}
	t.GrandTotalPaise = total + t.RoundOffPaise
	return t, nil
}
