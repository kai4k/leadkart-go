// Package gsttax works out the GST of an invoice line by head, the one rule the buy side (purchase
// bills, debit notes) and the sell side (the sales invoice) share.
//
// Within one state the tax is CGST plus SGST; between two states it is IGST (IGST Act 2017, sections
// 7 to 10: the place of supply against the supplier's location). Each head is worked out on its own,
// the way a GST invoice prints it: CGST = SGST = taxable × rate/2, each rounded half up to the paisa,
// and IGST = taxable × rate, rounded half up. The heads of an intra-state line are therefore never a
// split of the IGST figure: ₹35.10 at 1% is CGST ₹0.18 + SGST ₹0.18 = ₹0.36, where IGST is ₹0.35.
//
// An invoice total is rounded to the rupee with a round-off line ([RoundOff]).
//
// Money is int64 paise; a rate is in basis points (1800 = 18%).
package gsttax

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

// ErrInvalid is returned for a negative or out-of-range amount, or a rate that is not a GST slab.
var ErrInvalid = errors.New("gsttax: invalid")

// A rate is one of the GST 2.0 slabs (in force from 22 September 2025: 0, 5, 18 and 40%,
// commercepolicy.GSTSlabsBps) and nothing else. The one exception is [Sales] given an old bill's date:
// a return of those goods is taxed at the slabs of that day (12 and 28% included).

// MaxTaxablePaise bounds the taxable value of one line (₹1 lakh crore) so taxable × rate never
// overflows int64.
const MaxTaxablePaise int64 = 100_000_000_000_000

// Split is the tax of one line, or of a whole document, by head.
type Split struct {
	CGST int64
	SGST int64
	IGST int64
}

// Total is the sum of the three heads.
func (s Split) Total() int64 { return s.CGST + s.SGST + s.IGST }

// Add returns the head-wise sum.
func (s Split) Add(o Split) Split {
	return Split{CGST: s.CGST + o.CGST, SGST: s.SGST + o.SGST, IGST: s.IGST + o.IGST}
}

// Rates are the rates of tax by head, in basis points, as a return states them (ITC-04 table 4).
type Rates struct {
	CGSTBps int
	SGSTBps int
	IGSTBps int
}

// Intrastate reports whether a supply between the two state codes is within one state.
func Intrastate(supplierState, recipientState string) bool { return supplierState == recipientState }

// RatesFor gives the rate of each head for a supply between the two states at rateBps.
func RatesFor(supplierState, recipientState string, rateBps int) (Rates, error) {
	if err := checkStates(supplierState, recipientState); err != nil {
		return Rates{}, err
	}
	if err := checkRate(rateBps); err != nil {
		return Rates{}, err
	}
	if Intrastate(supplierState, recipientState) {
		return Rates{CGSTBps: rateBps / 2, SGSTBps: rateBps - rateBps/2}, nil
	}
	return Rates{IGSTBps: rateBps}, nil
}

// Compute returns the tax on taxablePaise at rateBps for a supply from supplierState to
// recipientState: CGST + SGST when the two state codes are equal, IGST otherwise. Both state codes
// are required.
func Compute(supplierState, recipientState string, taxablePaise int64, rateBps int) (Split, error) {
	if err := checkStates(supplierState, recipientState); err != nil {
		return Split{}, err
	}
	return ComputeHeads(Intrastate(supplierState, recipientState), taxablePaise, rateBps)
}

// ComputeHeads is [Compute] once the place of supply has been judged: CGST + SGST when intrastate,
// IGST otherwise. The sales documents keep the two state codes and judge it themselves (a side whose
// state is not known is taxed as a supply within the state).
func ComputeHeads(intrastate bool, taxablePaise int64, rateBps int) (Split, error) {
	if err := checkAmount(taxablePaise); err != nil {
		return Split{}, err
	}
	if err := checkRate(rateBps); err != nil {
		return Split{}, err
	}
	return heads(intrastate, taxablePaise, rateBps), nil
}

// heads is the arithmetic of [ComputeHeads] on an amount and a rate already judged.
func heads(intrastate bool, taxablePaise int64, rateBps int) Split {
	if !intrastate {
		return Split{IGST: halfUp(taxablePaise*int64(rateBps), 10000)}
	}
	// each head at half the rate, on its own: taxable × (rate/2) / 10000 = taxable × rate / 20000
	head := halfUp(taxablePaise*int64(rateBps), 20000)
	return Split{CGST: head, SGST: head}
}

// Sales is this package's rule as the value the sales documents are given (Orders' quotation.TaxRule):
// their domain stays free of this package and the app layer injects it, as Purchase injects it into its
// bill. One rule, the buy and the sell side.
type Sales struct {
	// BilledOn is the date of the old bill a return is against; zero is today's rates.
	BilledOn time.Time
}

// LineTax is [ComputeHeads] by head.
func (r Sales) LineTax(intrastate bool, taxablePaise int64, rateBps int) (cgst, sgst, igst int64, err error) {
	if r.BilledOn.IsZero() {
		s, err := ComputeHeads(intrastate, taxablePaise, rateBps)
		return s.CGST, s.SGST, s.IGST, err
	}
	if err := checkAmount(taxablePaise); err != nil {
		return 0, 0, 0, err
	}
	if !commercepolicy.IsGSTSlabOn(rateBps, r.BilledOn) {
		return 0, 0, 0, fmt.Errorf("%w: rate %d bps was not a GST slab on the bill's date", ErrInvalid, rateBps)
	}
	s := heads(intrastate, taxablePaise, rateBps)
	return s.CGST, s.SGST, s.IGST, nil
}

// RoundOff is [RoundOff].
func (Sales) RoundOff(totalPaise int64) int64 { return RoundOff(totalPaise) }

// Tax is the tax of a line at rateBps as one head, for a document whose place of supply is not fixed
// yet (a purchase order's value). A tax invoice always uses [Compute].
func Tax(taxablePaise int64, rateBps int) (int64, error) {
	if err := checkAmount(taxablePaise); err != nil {
		return 0, err
	}
	if err := checkRate(rateBps); err != nil {
		return 0, err
	}
	return halfUp(taxablePaise*int64(rateBps), 10000), nil
}

// RoundOff is the round-off line that takes an invoice total to the nearest rupee, half up: it is
// between -49 and +50 paise, and totalPaise + RoundOff(totalPaise) is a whole number of rupees.
func RoundOff(totalPaise int64) int64 {
	if totalPaise < 0 {
		return -RoundOff(-totalPaise)
	}
	return halfUp(totalPaise, 100)*100 - totalPaise
}

// halfUp divides a non-negative n by d, rounding half up.
func halfUp(n, d int64) int64 { return (n*2 + d) / (d * 2) }

func checkStates(supplierState, recipientState string) error {
	if supplierState == "" || recipientState == "" {
		return fmt.Errorf("%w: both state codes are required", ErrInvalid)
	}
	return nil
}

func checkAmount(taxablePaise int64) error {
	if taxablePaise < 0 || taxablePaise > MaxTaxablePaise {
		return fmt.Errorf("%w: taxable amount %d out of range", ErrInvalid, taxablePaise)
	}
	return nil
}

func checkRate(rateBps int) error {
	if !commercepolicy.IsGSTSlab(rateBps) {
		return fmt.Errorf("%w: rate %d bps is not a GST slab %v", ErrInvalid, rateBps, commercepolicy.GSTSlabsBps())
	}
	return nil
}
