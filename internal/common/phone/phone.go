// Package phone defines the [Number] value object — an E.164-formatted
// phone number used across Tenant.AdminContact, future Person profile
// fields, and CRM lead contacts.
//
// E.164 reference: ITU-T E.164 + RFC 3966. `+` followed by 8-15 digits;
// no spaces, no hyphens, no parentheses. Indian numbers are `+91` +
// 10 digits = 13 chars total; we allow the full E.164 range so the
// VO covers cross-border integrations later (B2B partners outside India).
//
// Domain-layer validation only — does NOT verify the number is in
// service or call SMS gateways. That's an Application-layer concern
// per `architecture.md` "Validation: DDD ctor (domain) +
// go-playground/validator (HTTP DTO)".
package phone

import (
	"errors"
	"fmt"
	"regexp"
)

// ErrInvalid is returned by [New] for any validation failure.
//
// Wrapped with [fmt.Errorf] so callers reach the specific reason via
// `err.Error()` while still pattern-matching on errors.Is.
var ErrInvalid = errors.New("phone: invalid")

// e164Pattern enforces ITU-T E.164: leading `+`, 8-15 digits, no
// other characters. {ITU-T E.164 (10/2010); RFC 3966 §5.1.}
var e164Pattern = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

// Number is a validated E.164 phone number. Zero value is rejected by
// the boundary checks in any aggregate that consumes it.
type Number struct {
	value string
}

// New validates raw against the E.164 pattern + returns a wrapped
// [Number] on success. The raw must already be in canonical form —
// callers (HTTP DTO mappers) strip spaces / hyphens / parentheses
// before invoking.
func New(raw string) (Number, error) {
	if raw == "" {
		return Number{}, fmt.Errorf("%w: empty", ErrInvalid)
	}
	if !e164Pattern.MatchString(raw) {
		return Number{}, fmt.Errorf("%w: %q is not E.164", ErrInvalid, raw)
	}
	return Number{value: raw}, nil
}

// String returns the E.164 representation.
func (n Number) String() string { return n.value }

// IsZero reports whether the number is the empty zero value.
func (n Number) IsZero() bool { return n.value == "" }

// Equal compares two phone numbers by value.
func (n Number) Equal(other Number) bool { return n.value == other.value }

// ParseIndianMobile reads an Indian mobile number as people write it ("98290 12345", "+91-98290-12345",
// "098290 12345", "0091 9829012345") as its E.164 form (+91 and 10 digits). Spaces, hyphens, dots and
// parentheses are dropped; a +91, 0091 or 91 country prefix or a leading trunk 0 is read off. The 10
// digits must start with 6 to 9 (an Indian mobile), so a landline with its STD code ("0141 2345678")
// is no mobile. false, with the zero Number, for anything else, an empty value included.
func ParseIndianMobile(raw string) (Number, bool) {
	digits := make([]byte, 0, len(raw))
	for i, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			digits = append(digits, byte(r))
		case r == '+' && len(digits) == 0 && i == leadingSpace(raw):
		case isSeparator(r):
		default:
			return Number{}, false
		}
	}
	d := string(digits)
	switch {
	case len(d) == 14 && d[:4] == "0091":
		d = d[4:]
	case len(d) == 12 && d[:2] == "91":
		d = d[2:]
	case len(d) == 11 && d[0] == '0':
		d = d[1:]
	}
	if len(d) != 10 || d[0] < '6' {
		return Number{}, false
	}
	return Number{value: "+91" + d}, true
}

// leadingSpace is the byte index of raw's first character that is not a space.
func leadingSpace(raw string) int {
	for i, r := range raw {
		if r != ' ' {
			return i
		}
	}
	return len(raw)
}

// isSeparator reports whether r is a character people write between a number's digits (space,
// hyphen, dot, parenthesis); ParseIndianMobile drops it.
func isSeparator(r rune) bool {
	return r == ' ' || r == '-' || r == '.' || r == '(' || r == ')'
}
