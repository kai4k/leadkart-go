package command

import (
	"errors"
	"fmt"
	"math/big"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// valueClaims stamps the taxable value and the tax by head of each short or rate-difference line (common/gsttax
// between the supplier's and the company's state; none for a supplier without a GSTIN, which charged none).
//
// Units of a bill line are worth their pro-rata share of the line's exact taxable value, counted
// cumulatively over the live notes, so the notes of every unit reverse the line to the paisa, whatever
// the unit rate rounds to. A short note takes no more units than are still billed. Every note's tax is the tax
// of all the value debited so far less what earlier notes took, so its input credit is reversed to the paisa
// too. A rate difference is at most what is left of the line's value.
func valueClaims(lines []debitnote.LineInput, reason debitnote.Reason, b *bill.Bill, ledger *debitnote.Ledger, d supplier.Details, companyState string) error {
	for n := range lines {
		l := &lines[n]
		if l.Qty < 1 || l.Qty > validate.MaxQty || l.RatePaise < 0 || l.RatePaise > validate.MaxRatePaise {
			continue // the note refuses the line's bounds itself
		}
		l.TaxablePaise = l.Qty * l.RatePaise
		before := ledger.Taken(b.ID().String(), l.BillLineNo)
		if err := valueBilled(l, reason, b.Lines()[l.BillLineNo-1], before); err != nil {
			return fmt.Errorf("%w: line %d: %w", debitnote.ErrInvalid, n+1, err)
		}
		if d.GSTIN != "" {
			if err := taxLine(l, before, d.StateCode, companyState); err != nil {
				return fmt.Errorf("%w: line %d: %w", debitnote.ErrInvalid, n+1, err)
			}
		}
		ledger.Add(b.ID().String(), reason, *l)
	}
	return nil
}

// roundOffOf is the bill's invoice round-off when this note debits the last units of the whole bill (every
// line's units, or all its value, taken by the live notes and this one) and no live note of the bill carries it
// yet, so a fully returned bill owes nothing and a failed note restores what it took.
func roundOffOf(lines []debitnote.LineInput, reason debitnote.Reason, b *bill.Bill, prior []*debitnote.DebitNote, ledger *debitnote.Ledger) int64 {
	if b == nil || reason == debitnote.ReasonRateDifference ||
		!slices.ContainsFunc(lines, func(l debitnote.LineInput) bool { return l.TaxablePaise > 0 }) ||
		slices.ContainsFunc(prior, func(n *debitnote.DebitNote) bool { return n.BillID() == b.ID().String() && n.RoundOff() != 0 }) {
		return 0
	}
	for i, whole := range b.Lines() {
		if t := ledger.Taken(b.ID().String(), i+1); t.Qty < whole.Qty && t.AllPaise < whole.TaxablePaise {
			return 0
		}
	}
	return b.RoundOff()
}

// valueBilled holds a note line to what is left of its bill line, and values the units it debits.
func valueBilled(l *debitnote.LineInput, reason debitnote.Reason, whole bill.Line, before debitnote.Debited) error {
	left := whole.TaxablePaise - before.AllPaise
	if reason == debitnote.ReasonRateDifference {
		if l.TaxablePaise > left {
			return fmt.Errorf("the difference %d is over the %d left of the billed line", l.TaxablePaise, max(left, 0))
		}
		return nil
	}
	if reason == debitnote.ReasonShort && before.Qty+l.Qty > whole.Qty {
		return fmt.Errorf("%d short of %d still billed", l.Qty, max(whole.Qty-before.Qty, 0))
	}
	upTo := shareOf(whole.TaxablePaise, min(before.Qty+l.Qty, whole.Qty), whole.Qty)
	l.TaxablePaise = max(min(upTo-before.QtyPaise, left), 0)
	if l.TaxablePaise == 0 && !reason.ReturnsGoods() {
		return errors.New("nothing is left of the billed line to debit")
	}
	return nil
}

// taxLine sets the line's tax heads: the tax of all the value debited of the bill line so far, less the tax
// the earlier notes took, so that their rounding is made up and never taken twice.
func taxLine(l *debitnote.LineInput, before debitnote.Debited, supplierState, companyState string) error {
	s, err := gsttax.Compute(supplierState, companyState, before.AllPaise+l.TaxablePaise, l.GSTRateBps)
	if err != nil {
		return err
	}
	l.CGSTPaise, l.SGSTPaise, l.IGSTPaise = max(s.CGST-before.CGSTPaise, 0), max(s.SGST-before.SGSTPaise, 0), max(s.IGST-before.IGSTPaise, 0)
	return nil
}

// shareOf is value×part/whole, floored, for 0 <= part <= whole (the product can pass an int64).
func shareOf(value, part, whole int64) int64 {
	p := new(big.Int).Mul(big.NewInt(value), big.NewInt(part))
	return p.Quo(p, big.NewInt(whole)).Int64()
}
