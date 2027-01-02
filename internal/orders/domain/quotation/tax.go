package quotation

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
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

// The fields of the parties a sale needs (completeness codes).
const (
	// FieldCompanyGSTIN is the company's GSTIN: an unregistered person may not collect GST (CGST Act
	// s.32(1)), and its first two digits are the company's state (GOR-I2).
	FieldCompanyGSTIN = "gstin"
	// FieldCompanyState is the state on the company's recorded address, printed on its invoices.
	FieldCompanyState = "state"
	// FieldCustomerState is the customer lead's state: the place of supply is where the goods go (IGST
	// Act s.10(1)(a)), never guessed, never the company's own state by default (GOR-I1).
	FieldCustomerState = "state_code"
	// customerPath is the request member a quotation's customer is named by.
	customerPath = "customer_lead_id"
)

// Seller is the company as a sale's GST needs it, as recorded now.
type Seller struct {
	ID, Name string
	// GSTState is the GST state code of its GSTIN (the first two digits); "" when it has no GSTIN.
	GSTState string
	// HasState is whether its recorded address names its state.
	HasState bool
}

// Buyer is the customer lead as a sale's GST needs it, as recorded now.
type Buyer struct {
	LeadID, Name string
	// State is the GST state code recorded on the lead; "" when none is.
	State string
	// GSTIN is "" for an unregistered customer.
	GSTIN string
}

func (s Seller) missing(field string, action completeness.Action) *completeness.MissingError {
	return &completeness.MissingError{Kind: completeness.KindCompany, RecordID: s.ID, RecordName: s.Name, Field: field, Action: action}
}

func (b Buyer) missing(action completeness.Action, path string) *completeness.MissingError {
	return &completeness.MissingError{
		Kind: completeness.KindCustomer, RecordID: b.LeadID, RecordName: b.Name, Field: FieldCustomerState, Action: action, Path: path,
	}
}

// QuoteBasis is the basis a quotation revision is taxed on: the company's state (from its GSTIN) and
// the customer's. A company without a GSTIN, or a customer whose state is not recorded, answers the
// [*completeness.MissingError] of quoting (the customer's on customer_lead_id): nothing is quoted with
// tax on a guess.
func QuoteBasis(s Seller, b Buyer, roundOff bool) (TaxBasis, error) {
	switch {
	case s.GSTState == "":
		return TaxBasis{}, s.missing(FieldCompanyGSTIN, completeness.ActionQuoting)
	case b.State == "":
		return TaxBasis{}, b.missing(completeness.ActionQuoting, customerPath)
	}
	return NewTaxBasis(s.GSTState, b.State, roundOff)
}

// CheckInvoiceParties is what invoicing needs of the parties as they are recorded now, in this order:
// the company's GSTIN and state, then the buyer's state. The first one missing answers its
// [*completeness.MissingError] of invoicing.
func CheckInvoiceParties(s Seller, b Buyer) error {
	switch {
	case s.GSTState == "":
		return s.missing(FieldCompanyGSTIN, completeness.ActionInvoicing)
	case !s.HasState:
		return s.missing(FieldCompanyState, completeness.ActionInvoicing)
	case b.State == "":
		return b.missing(completeness.ActionInvoicing, "")
	}
	return nil
}

// ErrTaxBasisChanged is an invoice of goods quoted on another GST state than the company or the customer
// has now: the tax type or place of supply would be wrong. Map to 409 tax_basis_changed.
var ErrTaxBasisChanged = errors.New("orders: the company's or the customer's GST state changed since the quotation was approved")

// CheckStates refuses parties whose GST states are no longer the basis's.
func (b TaxBasis) CheckStates(s Seller, buyer Buyer) error {
	if s.GSTState != b.CompanyState || buyer.State != b.PlaceOfSupply {
		return ErrTaxBasisChanged
	}
	return nil
}

// TaxBasis is what a sale's GST depends on. Both states are always known: a basis without either is
// refused ([NewTaxBasis], [TaxBasis.Validate]).
type TaxBasis struct {
	// CompanyState is the company's GST state code (the first two digits of its GSTIN).
	CompanyState string
	// PlaceOfSupply is the customer's GST state code: the state recorded on the customer lead.
	PlaceOfSupply string
	// RoundOff rounds the document total to the rupee (the company's invoice.round_off).
	RoundOff bool
}

// NewTaxBasis is the basis of a sale by a company in companyState to a customer in customerState
// (both GST state codes). Either one empty is [ErrInvalid]: the place of supply is never inferred
// ([QuoteBasis] names the record that misses it).
func NewTaxBasis(companyState, customerState string, roundOff bool) (TaxBasis, error) {
	b := TaxBasis{CompanyState: companyState, PlaceOfSupply: customerState, RoundOff: roundOff}
	return b, b.Validate()
}

// Validate refuses a basis without both states, and a state code that is not two digits.
func (b TaxBasis) Validate() error {
	for name, code := range map[string]string{"company_state": b.CompanyState, "place_of_supply": b.PlaceOfSupply} {
		if code == "" {
			return fmt.Errorf("%w: %s required", ErrInvalid, name)
		}
		if !stateCodeRE.MatchString(code) {
			return fmt.Errorf("%w: %s %q is not a GST state code", ErrInvalid, name, code)
		}
	}
	return nil
}

// Interstate reports whether the sale crosses a state line: IGST when the place of supply is another
// state than the company's, CGST + SGST within it.
func (b TaxBasis) Interstate() bool {
	return b.CompanyState != b.PlaceOfSupply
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

// LineAmount is one line's taxable value and its tax by head.
type LineAmount struct {
	TaxablePaise int64
	Tax          Tax
}

// LineAmounts works out every line of items on basis by rule, once per line: the one pass a document's
// totals and its per-HSN summary are both built from (GOR-M4). A line whose rate or value the tax rule
// does not accept (not a slab, or a value past its bound) is [ErrInvalid].
func LineAmounts(items []LineItem, basis TaxBasis, rule TaxRule) ([]LineAmount, error) {
	if rule == nil {
		return nil, ErrNoTaxRule
	}
	if err := basis.Validate(); err != nil {
		return nil, err
	}
	out := make([]LineAmount, len(items))
	for i, it := range items {
		taxable, tax, err := LineTax(it, basis, rule)
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		out[i] = LineAmount{TaxablePaise: taxable, Tax: tax}
	}
	return out, nil
}

// SumTotals adds the lines' amounts into the document's totals, with the round-off line when basis
// asks for it.
func SumTotals(amounts []LineAmount, basis TaxBasis, rule TaxRule) Totals {
	var t Totals
	for _, a := range amounts {
		t.SubtotalPaise += a.TaxablePaise
		t.Tax = t.Tax.Add(a.Tax)
	}
	total := t.SubtotalPaise + t.TaxPaise()
	if basis.RoundOff {
		t.RoundOffPaise = rule.RoundOff(total)
	}
	t.GrandTotalPaise = total + t.RoundOffPaise
	return t
}

// ComputeTotals works out the totals of items on basis by rule ([LineAmounts] then [SumTotals]).
func ComputeTotals(items []LineItem, basis TaxBasis, rule TaxRule) (Totals, error) {
	amounts, err := LineAmounts(items, basis, rule)
	if err != nil {
		return Totals{}, err
	}
	return SumTotals(amounts, basis, rule), nil
}
