package command

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// debited is what the live notes of a bill already took of one of its lines: from every note, and from the
// notes that debit units (short, expired, damaged; a rate difference takes value, not units).
type debited struct {
	allPaise int64
	qty      int64
	qtyPaise int64
	tax      gsttax.Split
}

func (d *debited) add(reason debitnote.Reason, l debitnote.Line) {
	d.allPaise += l.Taxable()
	if reason == debitnote.ReasonRateDifference {
		return
	}
	d.qty += l.Qty
	d.qtyPaise += l.Taxable()
	d.tax.CGST += l.CGSTPaise
	d.tax.SGST += l.SGSTPaise
	d.tax.IGST += l.IGSTPaise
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
// cumulatively over the bill's live notes, and their tax is the tax of the value debited so far less what
// those notes reversed: the notes of every unit reverse the line and its input credit to the paisa,
// whatever the unit rate rounds to. A rate difference is at most what is left of the line's value. A
// returned batch no bill line billed is worth its quantity at the receipt's rate.
func valueLines(lines []debitnote.LineInput, reason debitnote.Reason, b *bill.Bill, prior []*debitnote.DebitNote, d supplier.Details, companyState string) error {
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
			whole := b.Lines()[i]
			left := whole.TaxablePaise - before.allPaise
			if reason == debitnote.ReasonRateDifference {
				if l.TaxablePaise > left {
					return fmt.Errorf("%w: line %d: the difference %d is over the %d left of the billed line", debitnote.ErrInvalid, n+1, l.TaxablePaise, max(left, 0))
				}
			} else {
				upTo := shareOf(whole.TaxablePaise, min(before.qty+l.Qty, whole.Qty), whole.Qty)
				l.TaxablePaise = min(upTo-before.qtyPaise, left)
				if l.TaxablePaise <= 0 {
					return fmt.Errorf("%w: line %d: nothing is left of the billed line to debit", debitnote.ErrInvalid, n+1)
				}
			}
		}
		if d.GSTIN != "" {
			if err := taxLine(l, reason, before, d.StateCode, companyState); err != nil {
				return fmt.Errorf("%w: line %d: %w", debitnote.ErrInvalid, n+1, err)
			}
		}
		if i >= 0 {
			of(i).add(reason, *l)
		}
	}
	return nil
}

// taxLine sets the line's tax heads. A rate difference is taxed on its own value; debited units are taxed
// cumulatively, so that the rounding of earlier notes is made up.
func taxLine(l *debitnote.LineInput, reason debitnote.Reason, before debited, supplierState, companyState string) error {
	base, done := l.TaxablePaise, gsttax.Split{}
	if reason != debitnote.ReasonRateDifference {
		base, done = before.qtyPaise+l.TaxablePaise, before.tax
	}
	s, err := gsttax.Compute(supplierState, companyState, base, l.GSTRateBps)
	if err != nil {
		return err
	}
	l.CGSTPaise, l.SGSTPaise, l.IGSTPaise = max(s.CGST-done.CGST, 0), max(s.SGST-done.SGST, 0), max(s.IGST-done.IGST, 0)
	return nil
}

// shareOf is value×part/whole, floored, for 0 <= part <= whole (the product is taken in 128 bits).
func shareOf(value, part, whole int64) int64 {
	hi, lo := bits.Mul64(uint64(value), uint64(part))
	q, _ := bits.Div64(hi, lo, uint64(whole))
	return int64(q)
}
