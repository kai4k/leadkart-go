// Package pincode is the canonical India Post pincode lookup
// reference-data primitive per BRD §A-B.1.
//
// Layout per BRD §6 + ADR 0061 §"BuildingBlocks/Infrastructure/
// ReferenceData":
//
//	internal/common/refdata/pincode/
//	└── pincode.go            the Code and Lookup value objects
//
// The lookup port belongs to its consumer, and its adapter to the consumer's module (conformance
// design §4.9: a kernel leaf declares no interface and does no I/O).
//
// Data shape — India Post directory (data.gov.in seed) into
// `shared.pincodes`:
//
//	pincode      char(6)  PK
//	city         text     NOT NULL
//	district     text     NOT NULL
//	state        text     NOT NULL
//	state_code   char(2)  NOT NULL   (2-letter alpha — KA, MH, DL …)
//	state_gst_code text   NOT NULL   (2-digit GST state code — 27, 29, 07 …)
//
// Schema lives in the SHARED schema (no RLS) — reference data is the
// SAME for every tenant. Reads via the consumer's own port; writes via
// SuperAdmin endpoint (future slice — initial migration seeds the
// canonical India Post dump).
package pincode

import (
	"errors"
	"fmt"
	"regexp"
)

// ErrInvalid is the sentinel for VO invariant failures.
var ErrInvalid = errors.New("pincode: invalid")

// pattern enforces India-Post canon: 6 digits, first digit 1-9.
var pattern = regexp.MustCompile(`^[1-9][0-9]{5}$`)

// Code is the validated 6-digit pincode string. Constructed via [New];
// stored as the raw 6-char string (Postgres `char(6)`).
type Code string

// New validates raw against the India Post pattern.
func New(raw string) (Code, error) {
	if !pattern.MatchString(raw) {
		return "", fmt.Errorf("%w: %q is not a 6-digit pincode (first digit 1-9)", ErrInvalid, raw)
	}
	return Code(raw), nil
}

// MustNew is the init-time / test variant. Panics on invalid input.
// NEVER use in request-path code per CLAUDE.md "MustNewX init-time
// only" canon.
func MustNew(raw string) Code {
	c, err := New(raw)
	if err != nil {
		panic(err)
	}
	return c
}

// String returns the underlying 6-char form.
func (c Code) String() string { return string(c) }

// IsZero reports whether c is unset.
func (c Code) IsZero() bool { return c == "" }

// Lookup is the resolved row — the values the front-end auto-populates
// after the user types a pincode. Immutable VO.
type Lookup struct {
	Pincode      Code
	City         string
	District     string
	State        string
	StateCode    string // 2-letter alpha (KA, MH, DL)
	StateGSTCode string // 2-digit GST state code (27, 29, 07)
}
