// hsn.go — the canonical HSN (Harmonized System of
// Nomenclature) code VO used by Inventory products + Invoice tax lines
// for GSTR-1 export. Per BRD §6.4 + §6.5 + GST canon.
//
// HSN code structure (India GST):
//
//   - 4 digits — heading (mandatory for tenants with annual turnover
//     > ₹5 crore)
//   - 6 digits — subheading (international WCO standard)
//   - 8 digits — tariff item (mandatory for export + most pharma SKUs;
//     enables full duty / GST classification)
//
// LeadKart's tenants are primarily PCD pharma operators whose turnover
// typically exceeds the 4-digit threshold, so the 2-digit chapter alone is not
// accepted as a product code. Operators pick the granularity their accountant
// needs among 4, 6 and 8.
//
// THE rule, the only one in the codebase (the Product domain uses it): the
// value is trimmed of surrounding whitespace, then holds ASCII digits only,
// exactly 4, 6 or 8 of them. A leading zero is part of the code: chapters
// 01-09 are real (`0402` is milk and cream), so the first digit is NOT
// restricted.
//
// Note: GSTR-1 + GSTR-3B reporting requires the code AS DECLARED to the
// GST portal — we don't cross-validate against the HSN master table
// (47k+ entries; would couple LeadKart to a reference-data update
// cadence). Operators are trusted to enter the correct code per their
// CA's advice; we enforce structural validity only.
//
// It lives with the product (design 2026-12-12 §4.9, ADR 0051 amendment): Inventory is its one
// consumer.

package product

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidHSN is the sentinel for VO invariant failures.
var ErrInvalidHSN = errors.New("product: invalid HSN code")

// hsnPattern: 4, 6 or 8 ASCII digits, any first digit.
var hsnPattern = regexp.MustCompile(`^(?:[0-9]{4}|[0-9]{6}|[0-9]{8})$`)

// HSN is the validated HSN code string.
type HSN string

// NewHSN trims raw and validates it against the HSN rule above.
func NewHSN(raw string) (HSN, error) {
	t := strings.TrimSpace(raw)
	if !hsnPattern.MatchString(t) {
		return "", fmt.Errorf("%w: %q is not a valid HSN code (4, 6 or 8 digits)", ErrInvalidHSN, t)
	}
	return HSN(t), nil
}

// MustNewHSN is the init-time / test variant — panics on invalid input.
// NEVER use in request-path code per CLAUDE.md "MustNewX init-time
// only" canon.
func MustNewHSN(raw string) HSN {
	c, err := NewHSN(raw)
	if err != nil {
		panic(err)
	}
	return c
}

// String returns the underlying digit string.
func (c HSN) String() string { return string(c) }

// IsZero reports whether c is unset.
func (c HSN) IsZero() bool { return c == "" }

// Chapter returns the first 2 digits as the chapter classifier. Every
// valid HSN has at least 2 digits — caller is guaranteed a non-empty
// result for a non-zero HSN.
func (c HSN) Chapter() string {
	if len(c) < 2 {
		return ""
	}
	return string(c[:2])
}

// Heading returns the first 4 digits, or empty when the code is shorter
// than 4. Most pharma SKUs are 4+ digits, so this is the common
// granularity for tenant reporting.
func (c HSN) Heading() string {
	if len(c) < 4 {
		return ""
	}
	return string(c[:4])
}

// Subheading returns the first 6 digits, or empty when shorter.
func (c HSN) Subheading() string {
	if len(c) < 6 {
		return ""
	}
	return string(c[:6])
}

// Length returns the digit count — useful for GSTR-1 export which
// needs to know the operator's chosen granularity.
func (c HSN) Length() int { return len(c) }

// IsPharma reports whether the code falls under Chapter 30
// (Pharmaceutical Products) of the Indian HSN tariff. This is the
// dominant chapter for LeadKart's PCD-pharma tenants; the UI can use
// the flag for a "verify chapter looks right" sanity prompt at
// product-creation time.
func (c HSN) IsPharma() bool {
	return c.Chapter() == "30"
}
