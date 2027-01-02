// Package validate holds the checks only Purchase aggregates repeat: a non-negative amount, the printed
// document key, and the bounds of a document line. The checks every money aggregate shares (a UUID, a bounded
// text, a positive amount) live in common/fieldcheck. It carries no state; each caller passes its own sentinel, so
// a refusal still matches the aggregate's ErrInvalid.
package validate

import (
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

// ErrInvalid is the sentinel of a value one of these checks refuses when the caller names no sentinel of its own
// (a nil base). It is [fieldcheck.ErrInvalid] itself, so errors.Is matches either name, and each module's port
// mapping of it holds. Each aggregate passes its own ErrInvalid, so a refusal matches the aggregate's.
var ErrInvalid = fieldcheck.ErrInvalid

// MaxRoundOffPaise bounds how far a supplier's invoice total may be from the computed total, and so the
// round-off a bill holds and a debit note carries back: ₹100 each way (the columns' CHECK).
const MaxRoundOffPaise = 10000

// NonNegative refuses a negative amount or quantity.
func NonNegative(base error, name string, v int64) error {
	if v < 0 {
		return fmt.Errorf("%w: %s must be >= 0 (got %d)", fieldcheck.Or(base), name, v)
	}
	return nil
}

// DocKey normalises a document number a supplier prints (an invoice, a challan) for the duplicate
// guards: upper case, letters and digits only, so "inv/0042", "INV-0042" and "inv 0042" are one number.
func DocKey(no string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(no) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Bounds of a document line: quantity × rate stays far below int64 (10^7 × 10^8 = 10^15 paise, the
// taxable bound of common/gsttax), so no line total, tax or document sum can overflow.
const (
	// MaxQty is the largest quantity of one line (one crore units).
	MaxQty int64 = 10_000_000
	// MaxRatePaise is the largest unit rate (₹10 lakh a unit).
	MaxRatePaise int64 = 100_000_000
)

// Qty refuses a quantity below min (0 or 1) or above [MaxQty].
func Qty(base error, name string, v, minQty int64) error {
	if v < minQty || v > MaxQty {
		return fmt.Errorf("%w: %s must be %d..%d (got %d)", fieldcheck.Or(base), name, minQty, MaxQty, v)
	}
	return nil
}

// PaidRate refuses what [Rate] does and zero: a unit that is paid for has a price.
func PaidRate(base error, name string, v int64) error {
	if v == 0 {
		return fmt.Errorf("%w: %s is required", fieldcheck.Or(base), name)
	}
	return Rate(base, name, v)
}

// Rate refuses a negative unit rate or one above [MaxRatePaise].
func Rate(base error, name string, v int64) error {
	if v < 0 || v > MaxRatePaise {
		return fmt.Errorf("%w: %s must be 0..%d (got %d)", fieldcheck.Or(base), name, MaxRatePaise, v)
	}
	return nil
}
