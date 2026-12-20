package bill

import "github.com/leadkart/leadkart-go/internal/purchase/domain/validate"

// Amounts is the money of a bill before the supplier's invoice total: what [New] stores and what a
// preview of an unsaved bill shows.
type Amounts struct {
	Lines   []Line
	Charges []Charge
	// Tax and TaxablePaise cover the lines and the taxable charges.
	Tax                 Tax
	TaxablePaise        int64
	DiscountPaise       int64
	ChargesTaxablePaise int64
	ChargesExemptPaise  int64
	TCSPaise            int64
	// ComputedTotalPaise is the total before round-off.
	ComputedTotalPaise int64
	// held is a rate beyond the tolerance of its reference rate.
	held bool
}

// Calculate is the bill's money arithmetic. No lines is allowed here (a draft); [New] requires one.
func Calculate(lines []LineInput, charges []ChargeInput, tcsPaise int64, t Terms) (Amounts, error) {
	if err := t.check(); err != nil {
		return Amounts{}, err
	}
	built, tax, taxable, held, err := buildLines(lines, t)
	if err != nil {
		return Amounts{}, err
	}
	ch, err := buildCharges(charges, t)
	if err != nil {
		return Amounts{}, err
	}
	a := Amounts{Lines: built, Charges: ch.charges, Tax: tax.add(ch.tax), TaxablePaise: taxable + ch.taxable,
		ChargesTaxablePaise: ch.taxable, ChargesExemptPaise: ch.exempt, TCSPaise: tcsPaise, held: held}
	for _, l := range built {
		a.DiscountPaise += l.DiscountPaise
	}
	beforeTCS := a.TaxablePaise + a.Tax.Total() + a.ChargesExemptPaise
	if err := checkTCS(tcsPaise, beforeTCS); err != nil {
		return Amounts{}, err
	}
	a.ComputedTotalPaise = beforeTCS + tcsPaise
	return a, nil
}

// RoundOff is what takes the computed total to the supplier's invoice total; ok is false when that is
// further than tolerancePaise.
func (a Amounts) RoundOff(invoiceTotalPaise, tolerancePaise int64) (roundOff int64, ok bool) {
	roundOff = invoiceTotalPaise - a.ComputedTotalPaise
	return roundOff, roundOff <= tolerancePaise && roundOff >= -tolerancePaise
}

// parts is how the computed total is made up.
func (a Amounts) parts() ComputedParts {
	return ComputedParts{LinesTaxablePaise: a.TaxablePaise - a.ChargesTaxablePaise, DiscountPaise: a.DiscountPaise,
		ChargesTaxablePaise: a.ChargesTaxablePaise, ChargesExemptPaise: a.ChargesExemptPaise, TaxPaise: a.Tax.Total(),
		TCSPaise: a.TCSPaise, TotalPaise: a.ComputedTotalPaise}
}

// CheckCounts bounds the lines and header charges of one bill. A caller asks before it reads or locks the
// receipts the lines name; [Calculate] asks again.
func CheckCounts(lines, charges int) error {
	if lines > MaxLines {
		return errLineCount()
	}
	if charges > MaxCharges {
		return errChargeCount()
	}
	return nil
}

// CheckInvoiceTotal refuses a negative supplier's invoice total.
func CheckInvoiceTotal(paise int64) error {
	return validate.NonNegative(ErrInvalid, "invoice_total_paise", paise)
}
