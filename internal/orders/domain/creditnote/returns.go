package creditnote

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Condition is the state returned goods came back in; it decides whether the stock module puts them on the free
// balance of their batch or holds them in quarantine.
type Condition string

// The conditions goods come back in.
const (
	ConditionSaleable Condition = "saleable"
	ConditionExpired  Condition = "expired"
	ConditionDamaged  Condition = "damaged"
)

// IsValid reports whether c is a known condition.
func (c Condition) IsValid() bool {
	return c == ConditionSaleable || c == ConditionExpired || c == ConditionDamaged
}

// Return is units of one batch that came back. Free says they were given free (a scheme): they come back as stock
// only, with no value and no tax.
type Return struct {
	BatchID   string
	Qty       int64
	Condition Condition
	Free      bool
}

// ErrReturnExceedsShipped says the returns of a batch on a line, earlier notes included, would pass the units shipped
// from it on the invoice. Map to HTTP 422.
var ErrReturnExceedsShipped = errors.New("creditnote: more units returned than were shipped")

// ErrBatchNotOnLine says the invoice line did not ship from the batch. Map to HTTP 422.
var ErrBatchNotOnLine = errors.New("creditnote: the batch is not on the invoice line")

// checkReturns judges the returns asked against the batches of the invoice line and the returns already noted on it.
// Billed and free units are bounded apart. It answers the billed units returned before and by this request and the
// free ones of this request; index is the request's line.
func checkReturns(index int, item quotation.LineItem, line int, existing []*CreditNote, returns []Return) (before, now, free int64, err error) {
	shipped := map[string]int64{}
	for _, b := range item.Batches {
		shipped[b.BatchID] += b.Quantity
	}
	returned := map[string]int64{}
	var freeBefore int64
	for _, c := range standing(existing) {
		for _, l := range c.Lines() {
			if l.Line != line {
				continue
			}
			for _, r := range l.Returns {
				returned[r.BatchID] += r.Qty
				if r.Free {
					freeBefore += r.Qty
				} else {
					before += r.Qty
				}
			}
		}
	}
	for j, r := range returns {
		refuse := func(field string, err error) error {
			return &LineError{Index: index, Field: fmt.Sprintf("returns[%d].%s", j, field), Err: err}
		}
		onLine, ok := shipped[r.BatchID]
		kind, left := "billed", int64(item.Quantity)-before-now
		if r.Free {
			kind, left = "free", int64(item.FreeQuantity)-freeBefore-free
		}
		switch {
		case !r.Condition.IsValid():
			return 0, 0, 0, refuse("condition", fmt.Errorf("%w: condition %q", ErrInvalid, r.Condition))
		case !ok:
			return 0, 0, 0, refuse("batch_id", fmt.Errorf("%w: batch %q", ErrBatchNotOnLine, r.BatchID))
		case r.Qty <= 0:
			return 0, 0, 0, refuse("qty", fmt.Errorf("%w: quantity must be positive (got %d)", ErrInvalid, r.Qty))
		case r.Qty > onLine-returned[r.BatchID]:
			return 0, 0, 0, refuse("qty", fmt.Errorf("%w: %d of %d left to return", ErrReturnExceedsShipped, onLine-returned[r.BatchID], onLine))
		case r.Qty > left:
			return 0, 0, 0, refuse("qty", fmt.Errorf("%w: %d %s units left to return", ErrReturnExceedsShipped, max(left, 0), kind))
		}
		returned[r.BatchID] += r.Qty
		if r.Free {
			free += r.Qty
		} else {
			now += r.Qty
		}
	}
	return before, now, free, nil
}

// returnValue is the taxable value of the billed units returned now, out of the billed units that together carry full:
// the difference of the rounded running totals, so returning every unit over any number of notes adds up to full.
func returnValue(full, units, before, now int64) int64 {
	upTo := func(n int64) int64 {
		hi, lo := bits.Mul64(uint64(min(n, units)), uint64(full)) //nolint:gosec // all non-negative
		lo, carry := bits.Add64(lo, uint64(units/2), 0)           //nolint:gosec // units > 0
		q, _ := bits.Div64(hi+carry, lo, uint64(units))           //nolint:gosec // units > 0
		return int64(q)                                           //nolint:gosec // q <= full
	}
	return upTo(before+now) - upTo(before)
}

// OpeningReturn asks to take back units of one batch of goods billed before the books began here: there is no invoice
// line, so the caller names the product, its tax facts and the unit value credited.
type OpeningReturn struct {
	ProductID        string
	HSN              string
	Description      string
	GSTRateBps       int32
	Return           Return
	UnitTaxablePaise int64
}

// PriceOpening works out a credit note against an opening bill, taxed on basis by rule. Line numbers are positions in
// asks, and the note carries no round-off. The cap against the bill is the caller's ([CheckWithinInvoice]).
// billedOn is the old bill's date: its goods carry the slabs in force then.
func PriceOpening(asks []OpeningReturn, basis quotation.TaxBasis, billedOn time.Time, rule quotation.TaxRule) (Credit, error) {
	if len(asks) == 0 {
		return Credit{}, fmt.Errorf("%w: a credit note credits at least one line", ErrInvalid)
	}
	if rule == nil {
		return Credit{}, fmt.Errorf("%w: %w", ErrInvalid, quotation.ErrNoTaxRule)
	}
	var out Credit
	for i, a := range asks {
		refuse := func(field string, format string, args ...any) error {
			return &LineError{Index: i, Field: field, Err: fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)}
		}
		r := a.Return
		switch {
		case strings.TrimSpace(a.HSN) == "":
			return Credit{}, refuse("product_id", "the product has no HSN code")
		case !commercepolicy.IsGSTSlabOn(int(a.GSTRateBps), billedOn):
			return Credit{}, refuse("gst_rate_bps", "rate %d was not a GST slab on the bill's date", a.GSTRateBps)
		case strings.TrimSpace(r.BatchID) == "":
			return Credit{}, refuse("batch_id", "batch required")
		case !r.Condition.IsValid():
			return Credit{}, refuse("condition", "condition %q", r.Condition)
		case r.Qty <= 0:
			return Credit{}, refuse("qty", "quantity must be positive (got %d)", r.Qty)
		case a.UnitTaxablePaise < 0 || (a.UnitTaxablePaise == 0) != r.Free || a.UnitTaxablePaise > math.MaxInt64/r.Qty:
			return Credit{}, refuse("unit_taxable_paise", "unit value %d", a.UnitTaxablePaise)
		}
		taxable := r.Qty * a.UnitTaxablePaise
		c, s, g, err := rule.LineTax(!basis.Interstate(), taxable, int(a.GSTRateBps))
		if err != nil {
			return Credit{}, refuse("unit_taxable_paise", "%w", err)
		}
		tax := quotation.Tax{CGST: c, SGST: s, IGST: g}
		billed := r.Qty
		if r.Free {
			billed = 0
		}
		out.Lines = append(out.Lines, Line{
			Line: i, ProductID: a.ProductID, Description: a.Description, HSN: strings.TrimSpace(a.HSN), GSTRateBps: a.GSTRateBps,
			TaxablePaise: taxable, Tax: tax, Returns: []Return{r}, Units: r.Qty, BilledUnits: billed,
		})
		out.TaxablePaise += taxable // each line is bounded by the tax rule, so the sum cannot wrap
		out.Tax = out.Tax.Add(tax)
	}
	out.AmountPaise = out.TaxablePaise + out.Tax.Total()
	return out, nil
}
