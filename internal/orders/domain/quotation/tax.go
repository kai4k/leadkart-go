package quotation

import (
	"errors"
	"fmt"
	"regexp"
)

// GST of the sales documents (PUR-I26). A quotation revision, the order made from it and the order's
// invoice print the same figures because they share one [TaxBasis], frozen with the revision and
// copied onto the order and the invoice, and one rule, [ComputeTotals] over the injected [TaxRule]: the
// buy side's common/gsttax (each head worked out on its own per line and rounded half up to the paisa,
// IGST between states, CGST + SGST within one), and the total rounded to the rupee with a round-off line
// where the company asks for it (invoice.round_off = nearest_rupee). The domain is given the rule by its
// app layer, as Purchase's bill is: it stays free of the package and one rule serves both sides.

// TaxRule is the GST law the sales documents are taxed by (gsttax.Sales, injected by the app layer).
type TaxRule interface {
	// LineTax is the tax on taxablePaise at rateBps by head: CGST + SGST within the state, IGST
	// between states.
	LineTax(intrastate bool, taxablePaise int64, rateBps int) (cgst, sgst, igst int64, err error)
	// RoundOff takes a total to the nearest rupee: the round-off line.
	RoundOff(totalPaise int64) int64
}

// ErrNoTaxRule is a document asked to work out its tax without the rule.
var ErrNoTaxRule = errors.New("quotation: no tax rule")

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

// Tax is the GST of a line or a document, by head.
type Tax struct {
	CGST int64
	SGST int64
	IGST int64
}

// Total is the sum of the three heads.
func (t Tax) Total() int64 { return t.CGST + t.SGST + t.IGST }

// Add returns the head-wise sum.
func (t Tax) Add(o Tax) Tax {
	return Tax{CGST: t.CGST + o.CGST, SGST: t.SGST + o.SGST, IGST: t.IGST + o.IGST}
}

// Totals is the money of a sales document, in paise.
type Totals struct {
	// SubtotalPaise is the taxable value: the sum of sale rate times quantity.
	SubtotalPaise int64
	// Tax is the GST by head, the sum of each line's heads.
	Tax Tax
	// RoundOffPaise takes subtotal plus tax to the rupee (-49..+50); 0 without round-off.
	RoundOffPaise int64
	// GrandTotalPaise is subtotal + tax + round-off: what the customer owes.
	GrandTotalPaise int64
}

// TaxPaise is the GST of the document, all heads.
func (t Totals) TaxPaise() int64 { return t.Tax.Total() }

// LineTax is one line's taxable value and its tax by head under basis and rule.
func LineTax(it LineItem, basis TaxBasis, rule TaxRule) (taxable int64, tax Tax, err error) {
	if rule == nil {
		return 0, Tax{}, ErrNoTaxRule
	}
	taxable = it.UnitSalePaise * int64(it.Quantity)
	c, s, i, err := rule.LineTax(!basis.Interstate(), taxable, int(it.GstRateBps))
	if err != nil {
		return 0, Tax{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return taxable, Tax{CGST: c, SGST: s, IGST: i}, nil
}

// ComputeTotals works out the totals of items on basis by rule. A line whose rate or value the tax
// rule does not accept (above the highest slab, or a value past its bound) is [ErrInvalid].
func ComputeTotals(items []LineItem, basis TaxBasis, rule TaxRule) (Totals, error) {
	if rule == nil {
		return Totals{}, ErrNoTaxRule
	}
	var t Totals
	for i, it := range items {
		taxable, tax, err := LineTax(it, basis, rule)
		if err != nil {
			return Totals{}, fmt.Errorf("item[%d]: %w", i, err)
		}
		t.SubtotalPaise += taxable
		t.Tax = t.Tax.Add(tax)
	}
	total := t.SubtotalPaise + t.TaxPaise()
	if basis.RoundOff {
		t.RoundOffPaise = rule.RoundOff(total)
	}
	t.GrandTotalPaise = total + t.RoundOffPaise
	return t, nil
}
