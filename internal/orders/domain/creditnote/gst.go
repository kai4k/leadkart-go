package creditnote

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// GST of a sales credit note (review GOR-I6; CGST Act s.34 with Rule 53, GSTR-1 table 9B). A credit
// note reverses lines of the invoice it is issued against, by taxable value: returned units at the
// line's rate, or a price correction. Each credited line carries the invoice line's HSN and rate and
// its tax by head, worked out on the invoice's frozen [quotation.TaxBasis] by the same injected
// [quotation.TaxRule] the invoice was, so the note reports against the invoice's place of supply and
// heads. A line is never credited past what it still stands for, in taxable value or in any head; the
// note that credits the last of a line takes exactly what is left of each head, and the note that
// credits the last of the invoice takes what is left of its round-off, so the notes on an invoice add
// up to it to the paisa.

// LineRequest asks to credit taxable value on one line of the invoice.
type LineRequest struct {
	// Line is the invoice line's position (0-based, the order of the invoice's items).
	Line int
	// TaxablePaise is the taxable value credited on it, before tax: positive on a price correction, zero with Returns,
	// whose value is the units' own.
	TaxablePaise int64
	// Returns are the units that came back, by batch; empty for a price correction.
	Returns []Return
}

// Line is one credited line: the invoice line it reverses, that line's product, HSN and rate, the
// taxable value credited and its tax by head.
type Line struct {
	Line      int
	ProductID string
	HSN       string
	// Description is the product as named on a note against an opening bill, which has no invoice line to name it.
	Description  string
	GSTRateBps   int32
	TaxablePaise int64
	Tax          quotation.Tax
	Returns      []Return
	// Units are the packs, free ones included, the line takes back from the invoice (GSTR-1 table 12); 0 on a price
	// correction. BilledUnits are the billed ones among them (what the seller's sale shrinks by).
	Units       int64
	BilledUnits int64
}

// Credit is the money of a credit note: its lines, their taxable value and tax by head, the round-off
// (non-zero only on the note that closes the invoice) and the amount credited to the customer.
type Credit struct {
	Lines         []Line
	TaxablePaise  int64
	Tax           quotation.Tax
	RoundOffPaise int64
	AmountPaise   int64
}

// LineError is a refused line of the request: Index is its position in the request and Field what is wrong on it
// (the web marks lines[Index].Field; empty is taxable_value_paise). Err is one of this package's sentinels.
type LineError struct {
	Index int
	Field string
	Err   error
}

func (e *LineError) Error() string { return fmt.Sprintf("lines[%d]: %v", e.Index, e.Err) }

// Unwrap lets errors.Is find the sentinel.
func (e *LineError) Unwrap() error { return e.Err }

// lineLeft is what an invoice line still stands for: its taxable value and heads less every credited
// line of the notes already on the invoice.
type lineLeft struct {
	item    quotation.LineItem
	full    int64 // the line's taxable value as invoiced
	taxable int64
	tax     quotation.Tax
}

// remaining works out, per invoice line, what is still creditable, and the round-off not yet credited.
func remaining(inv *invoice.Invoice, existing []*CreditNote, rule quotation.TaxRule) ([]lineLeft, int64, error) {
	if rule == nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrInvalid, quotation.ErrNoTaxRule)
	}
	items := inv.LineItems()
	left := make([]lineLeft, len(items))
	for i, it := range items {
		taxable, tax, err := quotation.LineTax(it, inv.TaxBasis(), rule)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: invoice line %d: %w", ErrInvalid, i, err)
		}
		left[i] = lineLeft{item: it, full: taxable, taxable: taxable, tax: tax}
	}
	roundOff := inv.Totals().RoundOffPaise
	for _, c := range existing {
		for _, l := range c.Lines() {
			if l.Line < 0 || l.Line >= len(left) {
				return nil, 0, fmt.Errorf("%w: credit note %s credits line %d of an invoice of %d", ErrInvalid, c.ID(), l.Line, len(left))
			}
			left[l.Line].taxable -= l.TaxablePaise
			left[l.Line].tax = left[l.Line].tax.Add(quotation.Tax{CGST: -l.Tax.CGST, SGST: -l.Tax.SGST, IGST: -l.Tax.IGST})
		}
		roundOff -= c.RoundOffPaise()
	}
	return left, roundOff, nil
}

// Price works out a credit note against inv that credits asks, given the notes already on it, by rule
// (gsttax.Sales, injected by the app layer). A request without lines, a line named twice, a line the
// invoice does not have or a non-positive value is [ErrInvalid]; a value past what the line still
// stands for, or a head past what is left of it, is [ErrExceedsInvoice]; returns are bounded by the units each batch
// shipped on the line ([ErrBatchNotOnLine], [ErrReturnExceedsShipped]). A refused line comes as a
// [LineError] naming its position in asks.
func Price(inv *invoice.Invoice, existing []*CreditNote, asks []LineRequest, rule quotation.TaxRule) (Credit, error) {
	if len(asks) == 0 {
		return Credit{}, fmt.Errorf("%w: a credit note credits at least one line", ErrInvalid)
	}
	left, roundOffLeft, err := remaining(inv, existing, rule)
	if err != nil {
		return Credit{}, err
	}
	intrastate := !inv.TaxBasis().Interstate()
	seen := map[int]bool{}
	var out Credit
	for i, a := range asks {
		if a.Line < 0 || a.Line >= len(left) || seen[a.Line] || a.TaxablePaise < 0 || (a.TaxablePaise == 0 && len(a.Returns) == 0) {
			return Credit{}, &LineError{Index: i, Err: fmt.Errorf("%w: line %d (of %d, each once) with a positive taxable value (got %d)", ErrInvalid, a.Line, len(left), a.TaxablePaise)}
		}
		seen[a.Line] = true
		l := left[a.Line]
		var units, billed int64
		if len(a.Returns) > 0 {
			if a.TaxablePaise != 0 {
				return Credit{}, &LineError{Index: i, Err: fmt.Errorf("%w: line %d: returned units carry their own value, none is typed beside them", ErrInvalid, a.Line)}
			}
			before, now, err := checkReturns(i, l.item, a.Line, existing, a.Returns)
			if err != nil {
				return Credit{}, err
			}
			// Zero once price corrections have used up the line: the goods still come back.
			a.TaxablePaise = min(returnValue(l.full, l.item.Units(), before, now), l.taxable)
			units, billed = now, returnValue(int64(l.item.Quantity), l.item.Units(), before, now)
		}
		if a.TaxablePaise > l.taxable {
			return Credit{}, &LineError{Index: i, Err: fmt.Errorf("%w: line %d has %d paise of taxable value left to credit, %d asked", ErrExceedsInvoice, a.Line, l.taxable, a.TaxablePaise)}
		}
		tax := l.tax // the last of the line takes exactly what is left of each head
		if a.TaxablePaise < l.taxable {
			c, s, g, terr := rule.LineTax(intrastate, a.TaxablePaise, int(l.item.GstRateBps))
			if terr != nil {
				return Credit{}, &LineError{Index: i, Err: fmt.Errorf("%w: %w", ErrInvalid, terr)}
			}
			tax = quotation.Tax{CGST: c, SGST: s, IGST: g}
			if tax.CGST > l.tax.CGST || tax.SGST > l.tax.SGST || tax.IGST > l.tax.IGST {
				return Credit{}, &LineError{Index: i, Err: fmt.Errorf("%w: line %d's tax by head %+v is past what is left of it %+v", ErrExceedsInvoice, a.Line, tax, l.tax)}
			}
		}
		out.Lines = append(out.Lines, Line{
			Line: a.Line, ProductID: l.item.ProductID, HSN: strings.TrimSpace(l.item.HSN), GSTRateBps: l.item.GstRateBps,
			TaxablePaise: a.TaxablePaise, Tax: tax, Returns: append([]Return(nil), a.Returns...), Units: units, BilledUnits: billed,
		})
		out.TaxablePaise += a.TaxablePaise
		out.Tax = out.Tax.Add(tax)
		left[a.Line].taxable -= a.TaxablePaise
	}
	if closesInvoice(left) {
		out.RoundOffPaise = roundOffLeft
	}
	out.AmountPaise = out.TaxablePaise + out.Tax.Total() + out.RoundOffPaise
	return out, nil
}

// closesInvoice reports whether nothing of any line is left to credit.
func closesInvoice(left []lineLeft) bool {
	for _, l := range left {
		if l.taxable > 0 {
			return false
		}
	}
	return true
}

// Remainder is a request that credits everything inv still stands for: every line with taxable value
// left, for all of it (the cancellation note, which reverses the invoice). Empty when the invoice is
// fully credited.
func Remainder(inv *invoice.Invoice, existing []*CreditNote, rule quotation.TaxRule) ([]LineRequest, error) {
	left, _, err := remaining(inv, existing, rule)
	if err != nil {
		return nil, err
	}
	var out []LineRequest
	for i, l := range left {
		if l.taxable > 0 {
			out = append(out, LineRequest{Line: i, TaxablePaise: l.taxable})
		}
	}
	return out, nil
}

// checkCredit enforces a credit note's money: lines non-empty, each with a taxable value or returned units and
// no negative head, the totals the sums of the lines, the round-off a rupee's rounding at most, and
// the amount taxable + tax + round-off.
func checkCredit(c Credit) error {
	if len(c.Lines) == 0 {
		return fmt.Errorf("%w: lines required", ErrInvalid)
	}
	var taxable int64
	var tax quotation.Tax
	for i, l := range c.Lines {
		if err := checkLine(i, l); err != nil {
			return err
		}
		taxable += l.TaxablePaise
		tax = tax.Add(l.Tax)
	}
	switch {
	case taxable != c.TaxablePaise || tax != c.Tax:
		return fmt.Errorf("%w: totals %d %+v are not the lines' %d %+v", ErrInvalid, c.TaxablePaise, c.Tax, taxable, tax)
	case c.RoundOffPaise < -49 || c.RoundOffPaise > 50:
		return fmt.Errorf("%w: round_off_paise %d outside -49..50", ErrInvalid, c.RoundOffPaise)
	case c.AmountPaise != c.TaxablePaise+c.Tax.Total()+c.RoundOffPaise:
		return fmt.Errorf("%w: amount %d is not taxable + tax + round-off", ErrInvalid, c.AmountPaise)
	case c.AmountPaise < 0:
		return fmt.Errorf("%w: amount_paise must not be negative (got %d)", ErrInvalid, c.AmountPaise)
	}
	return nil
}

// checkLine enforces one credited line: money or returned units, no negative head, an HSN and sound returns.
func checkLine(i int, l Line) error {
	if l.TaxablePaise < 0 || (l.TaxablePaise == 0 && l.Units == 0) || l.BilledUnits < 0 || l.BilledUnits > l.Units ||
		l.Tax.CGST < 0 || l.Tax.SGST < 0 || l.Tax.IGST < 0 || l.Line < 0 {
		return fmt.Errorf("%w: line[%d] %+v", ErrInvalid, i, l)
	}
	if strings.TrimSpace(l.HSN) == "" {
		return fmt.Errorf("%w: line[%d] has no HSN code", ErrInvalid, i)
	}
	for _, r := range l.Returns {
		if r.BatchID == "" || r.Qty <= 0 || !r.Condition.IsValid() {
			return fmt.Errorf("%w: line[%d] return %+v", ErrInvalid, i, r)
		}
	}
	return nil
}

// IsLineError reports whether err names a refused request line, and which.
func IsLineError(err error) (*LineError, bool) {
	var le *LineError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}

// CancellationCredit is what the cancellation note of a cancelled order credits on inv, given the notes already on it
// and the part of it written off (writtenOffPaise, the receivable's): everything the invoice still stands for less the
// written-off part (billed − credited − written off), to the paisa, so the money the cancel frees is the money the
// person was asked about and a written-off part never turns into credit (F2, Task 10). Nothing written off is the whole
// remainder ([Remainder], its round-off included); a part is spread over the lines by their value ([creditUpTo]). A
// zero Credit (no lines) is nothing left to credit; a negative write-off is [ErrInvalid]. A cancelled order's goods
// are all back, so the note takes every unit no earlier note took ([withUnits]).
func CancellationCredit(inv *invoice.Invoice, existing []*CreditNote, writtenOffPaise int64, rule quotation.TaxRule) (Credit, error) {
	if writtenOffPaise < 0 {
		return Credit{}, fmt.Errorf("%w: written off %d", ErrInvalid, writtenOffPaise)
	}
	money, err := cancellationMoney(inv, existing, writtenOffPaise, rule)
	if err != nil {
		return Credit{}, err
	}
	return withUnits(money, inv, existing), nil
}

// withUnits puts on c every unit of each invoice line the existing notes have not taken, adding a line without money
// where c has none for it.
func withUnits(c Credit, inv *invoice.Invoice, existing []*CreditNote) Credit {
	for i, it := range inv.LineItems() {
		units, billed := it.Units(), int64(it.Quantity)
		for _, n := range existing {
			for _, l := range n.Lines() {
				if l.Line == i {
					units, billed = units-l.Units, billed-l.BilledUnits
				}
			}
		}
		if units <= 0 {
			continue
		}
		at := slices.IndexFunc(c.Lines, func(l Line) bool { return l.Line == i })
		if at < 0 {
			at = len(c.Lines)
			c.Lines = append(c.Lines, Line{Line: i, ProductID: it.ProductID, HSN: strings.TrimSpace(it.HSN), GSTRateBps: it.GstRateBps})
		}
		c.Lines[at].Units, c.Lines[at].BilledUnits = units, billed
	}
	slices.SortFunc(c.Lines, func(a, b Line) int { return cmp.Compare(a.Line, b.Line) })
	return c
}

// cancellationMoney is the money of [CancellationCredit].
func cancellationMoney(inv *invoice.Invoice, existing []*CreditNote, writtenOffPaise int64, rule quotation.TaxRule) (Credit, error) {
	if writtenOffPaise == 0 {
		asks, err := Remainder(inv, existing, rule)
		if err != nil || len(asks) == 0 {
			return Credit{}, err
		}
		return Price(inv, existing, asks, rule)
	}
	amount := RemainingPaise(inv.GrandTotalPaise(), existing) - writtenOffPaise
	if amount <= 0 {
		return Credit{}, nil
	}
	return creditUpTo(inv, existing, amount, rule)
}

// creditUpTo prices a note of exactly amount paise on inv, less than all it still stands for: each line with value left
// takes its share of amount by its gross value, then the largest taxable value whose gross (taxable + its heads by the
// rule) fits the share; the paise the rounding leaves are taken back one taxable paisa at a time, line by line, while
// they fit, and what is still left (a paisa or two of a head's rounding) is the note's round-off. A note that takes every
// line whole keeps the difference to amount as its round-off.
func creditUpTo(inv *invoice.Invoice, existing []*CreditNote, amount int64, rule quotation.TaxRule) (Credit, error) {
	left, _, err := remaining(inv, existing, rule)
	if err != nil {
		return Credit{}, err
	}
	intrastate := !inv.TaxBasis().Interstate()
	gross := func(i int, taxable int64) (int64, error) {
		l := left[i]
		if taxable == l.taxable {
			return taxable + l.tax.Total(), nil
		}
		c, s, g, err := rule.LineTax(intrastate, taxable, int(l.item.GstRateBps))
		return taxable + c + s + g, err
	}
	var whole int64
	for i, l := range left {
		if l.taxable > 0 {
			g, err := gross(i, l.taxable)
			if err != nil {
				return Credit{}, err
			}
			whole += g
		}
	}
	taken := make([]int64, len(left))
	var sum int64
	if amount >= whole {
		for i, l := range left {
			taken[i] = max(l.taxable, 0)
		}
		sum = whole
	} else {
		if sum, err = shareOut(left, taken, amount, whole, gross); err != nil {
			return Credit{}, err
		}
	}
	var asks []LineRequest
	for i, t := range taken {
		if t > 0 {
			asks = append(asks, LineRequest{Line: i, TaxablePaise: t})
		}
	}
	if len(asks) == 0 {
		return Credit{}, fmt.Errorf("%w: %d paise spread over no line", ErrInvalid, amount)
	}
	out, err := Price(inv, existing, asks, rule)
	if err != nil {
		return Credit{}, err
	}
	out.RoundOffPaise = amount - sum
	out.AmountPaise = out.TaxablePaise + out.Tax.Total() + out.RoundOffPaise
	if out.AmountPaise != amount || out.RoundOffPaise < -49 || out.RoundOffPaise > 50 {
		return Credit{}, fmt.Errorf("%w: %d paise priced as %d with a round-off of %d", ErrInvalid, amount, out.AmountPaise, out.RoundOffPaise)
	}
	return out, nil
}

// shareOut sets taken[i], the taxable value each line gives to a note of amount paise (less than whole, the gross of
// everything left), and returns the gross of what it took: a line's share is its gross value's part of amount, the
// largest taxable value whose gross fits it; the rest is taken back a taxable paisa at a time while it fits.
func shareOut(left []lineLeft, taken []int64, amount, whole int64, gross func(int, int64) (int64, error)) (int64, error) {
	var sum int64
	for i, l := range left {
		if l.taxable <= 0 {
			continue
		}
		lineGross, err := gross(i, l.taxable)
		if err != nil {
			return 0, err
		}
		share := lineGross * amount / whole                       // < lineGross: amount < whole
		t := share * 10_000 / (10_000 + int64(l.item.GstRateBps)) // the estimate; the heads' rounding may push it over
		g, err := gross(i, t)
		for err == nil && t > 0 && g > share {
			t--
			g, err = gross(i, t)
		}
		if err != nil {
			return 0, err
		}
		taken[i], sum = t, sum+g
	}
	for moved := true; moved && sum < amount; {
		moved = false
		for i, l := range left {
			if taken[i] >= l.taxable || sum >= amount {
				continue
			}
			now, err := gross(i, taken[i])
			if err != nil {
				return 0, err
			}
			next, err := gross(i, taken[i]+1)
			if err != nil {
				return 0, err
			}
			if sum-now+next <= amount {
				taken[i]++
				sum, moved = sum-now+next, true
			}
		}
	}
	return sum, nil
}
