package debitnote

import (
	"math/big"
	"slices"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// Slot is one bill line that billed a receipt line.
type Slot struct {
	BillID    string
	BillLine  int // from 1
	GRNID     string
	GRNLineNo int
	Qty       int64
}

// SlotsOf lists the bill lines of the bills, in order.
func SlotsOf(bills []*bill.Bill) []Slot {
	var out []Slot
	for _, b := range bills {
		for i, l := range b.Lines() {
			out = append(out, Slot{BillID: b.ID().String(), BillLine: i + 1, GRNID: l.GRNID, GRNLineNo: l.GRNLineNo, Qty: l.Qty})
		}
	}
	return out
}

// NamesReceipt reports whether a line of one of the notes returns or claims units of the receipt.
func NamesReceipt(notes []*DebitNote, grnID string) bool {
	return slices.ContainsFunc(notes, func(n *DebitNote) bool {
		return slices.ContainsFunc(n.lines, func(l Line) bool { return l.GRNID == grnID })
	})
}

// Debited is what live notes already took of a bill line: value and tax from every note, and units, with
// their value, from the notes that debit units (a rate difference takes value, not units).
type Debited struct {
	AllPaise, Qty, QtyPaise         int64
	CGSTPaise, SGSTPaise, IGSTPaise int64
}

// Units is how many units of a receipt line the live notes took: all of them, and those they took money for.
type Units struct{ All, Paid int64 }

type receiptLineKey struct {
	grnID  string
	lineNo int
}

// Ledger counts what a supplier's live debit notes took of its bill lines and receipt lines, whether or
// not a note names a bill: what one note debits no other note can debit again.
type Ledger struct {
	slots []Slot
	taken []Debited
	units map[receiptLineKey]Units
}

// NewLedger reads prior over slots (the live bills' lines, first-entered bill first). Notes that name a bill are
// placed first; the rest fill the bill lines of their receipt line in order.
func NewLedger(slots []Slot, prior []*DebitNote) *Ledger {
	l := &Ledger{slots: slots, taken: make([]Debited, len(slots)), units: map[receiptLineKey]Units{}}
	for _, named := range []bool{true, false} {
		for _, n := range prior {
			if (n.billID != "") != named {
				continue
			}
			for _, line := range n.lines {
				l.Add(n.billID, n.reason, line)
			}
		}
	}
	return l
}

// Slots returns the bill lines of a receipt line.
func (l *Ledger) Slots(grnID string, grnLineNo int) []Slot {
	var out []Slot
	for _, s := range l.slots {
		if s.GRNID == grnID && s.GRNLineNo == grnLineNo {
			out = append(out, s)
		}
	}
	return out
}

// Taken is what was debited of a bill line.
func (l *Ledger) Taken(billID string, billLine int) Debited {
	if i := slices.IndexFunc(l.slots, func(s Slot) bool { return s.BillID == billID && s.BillLine == billLine }); i >= 0 {
		return l.taken[i]
	}
	return Debited{}
}

// Units is what was debited of a receipt line.
func (l *Ledger) Units(grnID string, grnLineNo int) Units {
	return l.units[receiptLineKey{grnID, grnLineNo}]
}

// Add counts one line of a note that names billID ("" for none).
func (l *Ledger) Add(billID string, reason Reason, line Line) {
	if reason != ReasonRateDifference && line.GRNID != "" {
		k := receiptLineKey{line.GRNID, line.GRNLineNo}
		u := l.units[k]
		u.All += line.Qty
		if line.TaxablePaise > 0 {
			u.Paid += line.Qty
		}
		l.units[k] = u
	}
	if line.TaxablePaise == 0 && line.Tax() == 0 {
		return // stock only: it took nothing of a bill
	}
	ofLine := func(s Slot) bool { return s.GRNID == line.GRNID && s.GRNLineNo == line.GRNLineNo }
	if billID != "" {
		i := slices.IndexFunc(l.slots, func(s Slot) bool {
			if s.BillID != billID {
				return false
			}
			if line.BillLineNo > 0 {
				return s.BillLine == line.BillLineNo
			}
			return ofLine(s)
		})
		if i >= 0 {
			l.take(i, reason, line, line.Qty, line.Qty)
			return
		}
	}
	var idx []int
	for i, s := range l.slots {
		if line.GRNID != "" && ofLine(s) {
			idx = append(idx, i)
		}
	}
	left := line.Qty
	for n, i := range idx {
		qty := min(left, max(l.slots[i].Qty-l.taken[i].Qty, 0))
		if n == len(idx)-1 {
			qty = left
		}
		if qty == 0 {
			continue
		}
		l.take(i, reason, line, qty, line.Qty)
		left -= qty
	}
}

// take adds the share qty/of of the line to a slot.
func (l *Ledger) take(i int, reason Reason, line Line, qty, of int64) {
	share := func(v int64) int64 {
		p := new(big.Int).Mul(big.NewInt(v), big.NewInt(qty))
		return p.Quo(p, big.NewInt(of)).Int64()
	}
	t := &l.taken[i]
	t.AllPaise += share(line.TaxablePaise)
	t.CGSTPaise += share(line.CGSTPaise)
	t.SGSTPaise += share(line.SGSTPaise)
	t.IGSTPaise += share(line.IGSTPaise)
	if reason != ReasonRateDifference {
		t.Qty += qty
		t.QtyPaise += share(line.TaxablePaise)
	}
}
