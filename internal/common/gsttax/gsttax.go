// Package gsttax splits the GST of one invoice line into its heads. Within one state the tax is
// CGST plus SGST (half each); between two states it is IGST (GST Act 2017, sections 8 and 9 of the
// IGST Act: place of supply against the supplier's location). One function for the buy side and,
// when the sales invoice adopts it, the sell side.
//
// Money is int64 paise. The tax of a line is rounded half up to the paisa once; when it is split
// into CGST and SGST the odd paisa goes to CGST so the two always add up to the line's tax.
package gsttax

import (
	"errors"
	"fmt"
)

// ErrInvalid is returned for a negative amount or an out-of-range rate.
var ErrInvalid = errors.New("gsttax: invalid")

// maxRateBps bounds a rate given in basis points (hundredths of a percent: 1800 is 18%).
const maxRateBps = 2800

// Split is the tax of one line, by head.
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

// Compute returns the tax on taxablePaise at rateBps. It is intra-state (CGST + SGST) when the two
// state codes are equal, inter-state (IGST) otherwise. Both state codes are required.
func Compute(supplierState, companyState string, taxablePaise int64, rateBps int) (Split, error) {
	if taxablePaise < 0 {
		return Split{}, fmt.Errorf("%w: taxable amount %d is negative", ErrInvalid, taxablePaise)
	}
	if rateBps < 0 || rateBps > maxRateBps {
		return Split{}, fmt.Errorf("%w: rate %d bps out of range", ErrInvalid, rateBps)
	}
	if supplierState == "" || companyState == "" {
		return Split{}, fmt.Errorf("%w: both state codes are required", ErrInvalid)
	}
	// half up: (taxable * rate + 5000) / 10000
	tax := (taxablePaise*int64(rateBps) + 5000) / 10000
	if supplierState != companyState {
		return Split{IGST: tax}, nil
	}
	sgst := tax / 2
	return Split{CGST: tax - sgst, SGST: sgst}, nil
}
