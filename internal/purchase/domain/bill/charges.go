package bill

// Line discounts, header charges and TCS. A line's discounts are taken in the order Indian invoices print
// them: the trade percentage of the gross, then the scheme amount, then the cash percentage of what is left.
// A charge (freight, packing, insurance, other) is either taxed at a GST slab of its own or exempt. TCS is
// what the supplier collected on the invoice (Income Tax s.206C), at most one percent.

import (
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// ErrTCSTooHigh — the TCS entered is above one percent of the invoice value before it (422).
var ErrTCSTooHigh = errors.New("bill: the TCS is above one percent of the invoice value")

// ChargeKind is what a header charge is for.
type ChargeKind string

// The charge kinds.
const (
	ChargeFreight   ChargeKind = "freight"
	ChargePacking   ChargeKind = "packing"
	ChargeInsurance ChargeKind = "insurance"
	ChargeOther     ChargeKind = "other"
)

func errChargeCount() error { return fmt.Errorf("%w: at most %d charges", ErrInvalid, MaxCharges) }

// MaxCharges bounds the header charges of a bill.
const MaxCharges = 10

const (
	maxChargeLabelChars = 60
	// maxChargePaise is the largest single charge (₹10 crore): it keeps the totals far from overflow.
	maxChargePaise = validate.MaxRatePaise * 100
	// fullBps is 100 % in basis points.
	fullBps = 10000
)

// ChargeInput is what the caller states of a charge. A nil GSTRateBps is an exempt charge; Label is required
// for [ChargeOther].
type ChargeInput struct {
	Kind        ChargeKind
	Label       string
	AmountPaise int64
	GSTRateBps  *int
}

// Charge is one header charge with its tax by head (none when exempt or the supplier is unregistered).
type Charge struct {
	Kind        ChargeKind `json:"kind"`
	Label       string     `json:"label"`
	AmountPaise int64      `json:"amount_paise"`
	GSTRateBps  *int       `json:"gst_rate_bps"`
	Tax         Tax        `json:"tax"`
}

// ComputedParts is how a bill's computed total is made up:
// lines + taxable charges + exempt charges + tax + TCS + round-off = total.
type ComputedParts struct {
	LinesTaxablePaise   int64
	DiscountPaise       int64
	ChargesTaxablePaise int64
	ChargesExemptPaise  int64
	TaxPaise            int64
	TCSPaise            int64
	RoundOffPaise       int64
	TotalPaise          int64
}

// percentOf is bps of v, half up.
func percentOf(v int64, bps int) int64 { return (v*int64(bps) + fullBps/2) / fullBps }

// lineTaxable is a line's gross, discount and taxable value.
func lineTaxable(qty, ratePaise int64, tradeBps int, schemePaise int64, cashBps int) (gross, discount, taxable int64, err error) {
	if tradeBps < 0 || tradeBps > fullBps || cashBps < 0 || cashBps > fullBps || schemePaise < 0 {
		return 0, 0, 0, fmt.Errorf("%w: discounts are percentages of 0..100 and a scheme amount of 0 or more", ErrInvalid)
	}
	gross = qty * ratePaise
	rest := gross - percentOf(gross, tradeBps)
	if schemePaise > rest {
		return 0, 0, 0, fmt.Errorf("%w: the scheme discount is more than what is left of the line", ErrInvalid)
	}
	rest -= schemePaise
	taxable = rest - percentOf(rest, cashBps)
	return gross, gross - taxable, taxable, nil
}

type charged struct {
	charges         []Charge
	tax             Tax
	taxable, exempt int64
}

func buildCharges(in []ChargeInput, t Terms) (charged, error) {
	var out charged
	if len(in) > MaxCharges {
		return out, errChargeCount()
	}
	for i, c := range in {
		pre := fmt.Sprintf("charge %d", i+1)
		switch c.Kind {
		case ChargeFreight, ChargePacking, ChargeInsurance, ChargeOther:
		default:
			return out, fmt.Errorf("%w: %s: unknown kind %q", ErrInvalid, pre, c.Kind)
		}
		label, err := fieldcheck.Text(ErrInvalid, pre+" label", c.Label, maxChargeLabelChars, c.Kind != ChargeOther)
		if err != nil {
			return out, err
		}
		if c.AmountPaise <= 0 || c.AmountPaise > maxChargePaise {
			return out, fmt.Errorf("%w: %s: amount_paise must be 1..%d", ErrInvalid, pre, maxChargePaise)
		}
		ch := Charge{Kind: c.Kind, Label: label, AmountPaise: c.AmountPaise, GSTRateBps: c.GSTRateBps}
		if c.GSTRateBps == nil {
			out.exempt += c.AmountPaise
		} else {
			// An unregistered supplier charges no tax, but the slab is stored and shown either way.
			if !commercepolicy.IsGSTSlab(*c.GSTRateBps) {
				return out, fmt.Errorf("%w: %s: gst_rate_bps %d is not a GST slab", ErrInvalid, pre, *c.GSTRateBps)
			}
			if t.SupplierRegistered {
				tax, terr := t.TaxOf(c.AmountPaise, *c.GSTRateBps)
				if terr != nil {
					return out, fmt.Errorf("%w: %s: %w", ErrInvalid, pre, terr)
				}
				ch.Tax = tax
			}
			out.taxable += c.AmountPaise
			out.tax = out.tax.add(ch.Tax)
		}
		out.charges = append(out.charges, ch)
	}
	return out, nil
}

// checkTCS refuses a negative TCS, or one above one percent of value (rounded up to the rupee).
// Callers pass the invoice before TCS and before round-off. Leaving the round-off (under one rupee) out
// is intentional: it moves the one percent cap by at most a paisa.
func checkTCS(tcs, value int64) error {
	if err := validate.NonNegative(ErrInvalid, "tcs_paise", tcs); err != nil {
		return err
	}
	if limit := (value + fullBps - 1) / fullBps * 100; tcs > limit {
		return fmt.Errorf("%w: %d paise entered, at most %d", ErrTCSTooHigh, tcs, limit)
	}
	return nil
}
