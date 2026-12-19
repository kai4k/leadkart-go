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

// debited is what the live notes of a bill already took of one of its lines: value and tax from every note,
// and units, with their value, from the notes that debit units (short, expired, damaged; a rate difference
// takes value, not units).
type debited struct {
	allPaise int64
	qty      int64
	qtyPaise int64
	tax      gsttax.Split
}

func (d *debited) add(reason debitnote.Reason, l debitnote.Line) {
	d.allPaise += l.Taxable()
	d.tax.CGST += l.CGSTPaise
	d.tax.SGST += l.SGSTPaise
	d.tax.IGST += l.IGSTPaise
	if reason == debitnote.ReasonRateDifference {
		return
	}
	d.qty += l.Qty
	d.qtyPaise += l.Taxable()
}

// billLineOf is the index of the bill line a note line debits: the one it names, else the one that billed
// its receipt line; -1 for a returned batch the bill did not bill.
func billLineOf(b *bill.Bill, l debitnote.Line) int {
	if l.BillLineNo > 0 {
		return l.BillLineNo - 1
	}
	return slices.IndexFunc(b.Lines(), func(x bill.Line) bool { return x.GRNID == l.GRNID && x.GRNLineNo == l.GRNLineNo })
}

// valueLines stamps each line's taxable value and its tax by head (common/gsttax between the supplier's and
// the company's state; none for a supplier without a GSTIN, which charged none).
//
// Units of a bill line are worth their pro-rata share of the line's exact taxable value, counted
// cumulatively over the bill's live notes, so the notes of every unit reverse the line to the paisa, whatever
// the unit rate rounds to. A short note takes no more units than are still billed; a returned batch may hold
// more (free units are never billed), and is worth the billed ones only. Every note's tax is the tax of all the
// value debited so far less what earlier notes took, so its input credit is reversed to the paisa too. A rate
// difference is at most what is left of the line's value. A returned batch no bill line billed is worth its
// quantity at the receipt's rate.
//
// It returns the round-off the note carries ([roundOffOf]).
func valueLines(lines []debitnote.LineInput, reason debitnote.Reason, b *bill.Bill, prior []*debitnote.DebitNote, d supplier.Details, companyState string) (int64, error) {
	taken := map[int]*debited{}
	of := func(i int) *debited {
		if taken[i] == nil {
			taken[i] = &debited{}
		}
		return taken[i]
	}
	if b != nil {
		for _, n := range prior {
			for _, l := range n.Lines() {
				if i := billLineOf(b, l); i >= 0 {
					of(i).add(n.Reason(), l)
				}
			}
		}
	}
	for n := range lines {
		l := &lines[n]
		if l.Qty < 1 || l.Qty > validate.MaxQty || l.RatePaise < 0 || l.RatePaise > validate.MaxRatePaise {
			continue // the note refuses the line's bounds itself
		}
		i := -1
		if b != nil {
			i = billLineOf(b, *l)
		}
		l.TaxablePaise = l.Qty * l.RatePaise
		var before debited
		if i >= 0 {
			before = *of(i)
			if err := valueBilled(l, reason, b.Lines()[i], before); err != nil {
				return 0, fmt.Errorf("%w: line %d: %w", debitnote.ErrInvalid, n+1, err)
			}
		}
		if d.GSTIN != "" {
			if err := taxLine(l, before, d.StateCode, companyState); err != nil {
				return 0, fmt.Errorf("%w: line %d: %w", debitnote.ErrInvalid, n+1, err)
			}
		}
		if i >= 0 {
			of(i).add(reason, *l)
		}
	}
	return roundOffOf(lines, reason, b, prior, taken), nil
}

// roundOffOf is the bill's invoice round-off when this note debits the last units of the whole bill (every
// line's units, or all its value, taken by the live notes and this one) and no live note carries it yet, so a
// fully returned bill owes nothing and a failed note restores what it took. A rounded-up total is taken only as
// far as is still owed after the lines: money already paid towards it stays paid.
func roundOffOf(lines []debitnote.LineInput, reason debitnote.Reason, b *bill.Bill, prior []*debitnote.DebitNote, taken map[int]*debited) int64 {
	if b == nil || reason == debitnote.ReasonRateDifference ||
		slices.ContainsFunc(prior, func(n *debitnote.DebitNote) bool { return n.RoundOff() != 0 }) {
		return 0
	}
	for i, whole := range b.Lines() {
		if t := taken[i]; t == nil || (t.qty < whole.Qty && t.allPaise < whole.TaxablePaise) {
			return 0
		}
	}
	if b.RoundOff() <= 0 {
		return b.RoundOff()
	}
	owed := b.Outstanding()
	for _, l := range lines {
		owed -= l.TaxablePaise + l.CGSTPaise + l.SGSTPaise + l.IGSTPaise
	}
	return min(b.RoundOff(), max(owed, 0))
}

// valueBilled holds a note line to what is left of its bill line, and values the units it debits.
func valueBilled(l *debitnote.LineInput, reason debitnote.Reason, whole bill.Line, before debited) error {
	left := whole.TaxablePaise - before.allPaise
	if reason == debitnote.ReasonRateDifference {
		if l.TaxablePaise > left {
			return fmt.Errorf("the difference %d is over the %d left of the billed line", l.TaxablePaise, max(left, 0))
		}
		return nil
	}
	if reason == debitnote.ReasonShort && before.qty+l.Qty > whole.Qty {
		return fmt.Errorf("%d short of %d still billed", l.Qty, max(whole.Qty-before.qty, 0))
	}
	upTo := shareOf(whole.TaxablePaise, min(before.qty+l.Qty, whole.Qty), whole.Qty)
	l.TaxablePaise = min(upTo-before.qtyPaise, left)
	if l.TaxablePaise <= 0 {
		return errors.New("nothing is left of the billed line to debit")
	}
	return nil
}

// taxLine sets the line's tax heads: the tax of all the value debited of the bill line so far, less the tax
// the earlier notes took, so that their rounding is made up and never taken twice.
func taxLine(l *debitnote.LineInput, before debited, supplierState, companyState string) error {
	s, err := gsttax.Compute(supplierState, companyState, before.allPaise+l.TaxablePaise, l.GSTRateBps)
	if err != nil {
		return err
	}
	l.CGSTPaise, l.SGSTPaise, l.IGSTPaise = max(s.CGST-before.tax.CGST, 0), max(s.SGST-before.tax.SGST, 0), max(s.IGST-before.tax.IGST, 0)
	return nil
}

// shareOf is value×part/whole, floored, for 0 <= part <= whole (the product can pass an int64).
func shareOf(value, part, whole int64) int64 {
	p := new(big.Int).Mul(big.NewInt(value), big.NewInt(part))
	return p.Quo(p, big.NewInt(whole)).Int64()
}
