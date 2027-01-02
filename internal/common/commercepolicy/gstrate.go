package commercepolicy

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// GST rate limits. A rate is basis points of the taxable value (500 is 5%).
const (
	GSTLabelMaxChars       = 40
	GSTConfirmedByMaxChars = 120
	// DateLayout is the wire form of a date (confirmed_on, a filing date).
	DateLayout = "2006-01-02"
)

// GST 2.0 (in force from 22 September 2025): goods are taxed at one of these rates, in basis points:
// nil, 5%, 18% and the 40% demerit rate, and at no other. This is the one rate rule: the company's GST
// rate list, the product master, the purchase material master, every document line and the tax
// arithmetic (common/gsttax) take only these; the retired 12% and 28% are taken only by a return against an
// opening bill dated before GST 2.0 ([IsGSTSlabOn]). This list is the single source in code; the schema repeats it
// in four CHECKs (migration 20261130080007) and the spec as an enum. A change of the slabs by the GST
// Council is a code release plus a migration, never a company setting (ADR 0070, addendum of 2026-12-03).
var gstSlabsBps = []int{0, 500, 1800, 4000}

var (
	gst2From     = time.Date(2025, 9, 22, 0, 0, 0, 0, time.UTC)
	gst1SlabsBps = []int{0, 500, 1200, 1800, 2800}
)

// MaxGSTRateBps is the highest GST rate (the 40% slab).
const MaxGSTRateBps = 4000

// GSTSlabsBps returns the GST 2.0 slabs (a copy), ascending.
func GSTSlabsBps() []int { return slices.Clone(gstSlabsBps) }

// IsGSTSlab reports whether rateBps is a GST 2.0 slab.
func IsGSTSlab(rateBps int) bool { return slices.Contains(gstSlabsBps, rateBps) }

// IsGSTSlabOn reports whether rateBps was a slab on day. Only a return of goods billed before GST 2.0 asks: it
// carries the rate the old bill charged (CGST Act s.14, s.34).
func IsGSTSlabOn(rateBps int, day time.Time) bool {
	if day.Before(gst2From) {
		return slices.Contains(gst1SlabsBps, rateBps)
	}
	return IsGSTSlab(rateBps)
}

// CodeNotAGSTSlab refuses a rate inside 0..[MaxGSTRateBps] that is not a GST 2.0 slab.
const CodeNotAGSTSlab = "not_a_gst_slab"

// GSTRateCode is the code a rate breaks, or "": [CodeOutOfRange] outside 0..[MaxGSTRateBps],
// [CodeNotAGSTSlab] inside it but not a slab.
func GSTRateCode(rateBps int) string {
	switch {
	case rateBps < 0 || rateBps > MaxGSTRateBps:
		return CodeOutOfRange
	case !IsGSTSlab(rateBps):
		return CodeNotAGSTSlab
	}
	return ""
}

// GSTRate is one entry of a company's GST rate list. The company confirms each
// rate by name, and LeadKart checks the rate against the law: it must be a GST 2.0
// slab ([IsGSTSlab]; ADR 0070, addendum of 2026-12-03, supersedes D5's "LeadKart
// does not check a rate"). A rate is deactivated, never deleted, because products
// and documents refer to it.
type GSTRate struct {
	ID          string `json:"id"`
	RateBps     int    `json:"rate_bps"`
	Label       string `json:"label"`
	ConfirmedBy string `json:"confirmed_by"`
	ConfirmedOn string `json:"confirmed_on"`
	Active      bool   `json:"active"`
}

// Stable codes of a refused GST rate field, carried in errors{field:[code]}.
const (
	CodeRequired          = "required"
	CodeTooLong           = "too_long"
	CodeInvalidCharacters = "invalid_characters"
	CodeOutOfRange        = "out_of_range"
	CodeInvalidFormat     = "invalid_format"
	CodeDuplicate         = "duplicate"
	CodeInFuture          = "in_future"
)

// ErrInvalidFields is the sentinel for refused fields; the field codes are in a
// [FieldErrors].
var ErrInvalidFields = errors.New("commercepolicy: invalid fields")

// FieldErrors maps a field name to its stable refusal codes.
type FieldErrors map[string][]string

func (f FieldErrors) add(field, code string) {
	if !slices.Contains(f[field], code) {
		f[field] = append(f[field], code)
	}
}

// Err returns nil for no errors, else the map as an error wrapping [ErrInvalidFields].
func (f FieldErrors) Err() error {
	if len(f) == 0 {
		return nil
	}
	return &fieldErrorsError{fields: f}
}

type fieldErrorsError struct{ fields FieldErrors }

func (e *fieldErrorsError) Error() string   { return "commercepolicy: invalid fields" }
func (e *fieldErrorsError) Is(t error) bool { return t == ErrInvalidFields }

// Fields returns the field errors an error from this package carries, or nil.
func Fields(err error) FieldErrors {
	var fe *fieldErrorsError
	if errors.As(err, &fe) {
		return fe.fields
	}
	return nil
}

// CheckGSTRate returns the field errors of a rate's editable fields: the rate,
// the label and the confirming person's name. Field names are the wire names.
func CheckGSTRate(rateBps int, label, confirmedBy string) FieldErrors {
	errs := FieldErrors{}
	if code := GSTRateCode(rateBps); code != "" {
		errs.add("rate_bps", code)
	}
	checkLine(errs, "label", label, GSTLabelMaxChars)
	checkLine(errs, "confirmed_by", confirmedBy, GSTConfirmedByMaxChars)
	return errs
}

// CheckDate returns the code a date string breaks, or "".
func CheckDate(s string) string {
	if _, err := time.Parse(DateLayout, s); err != nil {
		return CodeInvalidFormat
	}
	return ""
}

// checkLine records the rule a one-line text field breaks.
func checkLine(errs FieldErrors, field, v string, maxChars int) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		errs.add(field, CodeRequired)
	case utf8.RuneCountInString(v) > maxChars:
		errs.add(field, CodeTooLong)
	case !humantext.Valid(v) || strings.ContainsRune(v, 0):
		errs.add(field, CodeInvalidCharacters)
	}
}

// NormalizeLabel is the stored form of a label: trimmed.
func NormalizeLabel(s string) string { return strings.TrimSpace(s) }

// SameRate reports whether two entries are the same rate under the same label,
// which a company's list holds once (case-insensitive label).
func SameRate(a, b GSTRate) bool {
	return a.RateBps == b.RateBps && strings.EqualFold(NormalizeLabel(a.Label), NormalizeLabel(b.Label))
}

// validateGSTRates checks the list as stored: each entry valid, no duplicate ID,
// no duplicate (rate, label), ordered by rate then label.
func validateGSTRates(rates []GSTRate) []string {
	var codes []string
	for i, r := range rates {
		if r.ID == "" {
			codes = append(codes, CodeRequired)
		}
		if len(CheckGSTRate(r.RateBps, r.Label, r.ConfirmedBy)) > 0 || CheckDate(r.ConfirmedOn) != "" {
			codes = append(codes, CodeInvalidFormat)
		}
		for _, o := range rates[i+1:] {
			if o.ID == r.ID || SameRate(o, r) {
				codes = append(codes, CodeDuplicate)
			}
		}
	}
	return codes
}

// SortGSTRates orders a list by rate, then label, then ID: the one order every
// reader sees.
func SortGSTRates(rates []GSTRate) {
	slices.SortFunc(rates, func(a, b GSTRate) int {
		if a.RateBps != b.RateBps {
			return a.RateBps - b.RateBps
		}
		if c := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// GST 2.0's slabs are statutory: a new company starts with each of them as an active rate (owner,
// 2026-12-11, superseding ADR 0070's "the list starts empty"). They are confirmed by the law itself,
// on the day it took effect.
const (
	// StatutoryGSTConfirmedOn is the day GST 2.0's slabs took effect (22 September 2025).
	StatutoryGSTConfirmedOn = "2025-09-22"
	// StatutoryGSTConfirmedBy names who confirmed a seeded rate: the law, as LeadKart seeds it.
	StatutoryGSTConfirmedBy = "GST 2.0 statutory slab (seeded by LeadKart)"
)

// StatutoryGSTLabel is a seeded slab's label: "GST 5%" for 500 bps.
func StatutoryGSTLabel(rateBps int) string {
	return "GST " + strconv.Itoa(rateBps/100) + "%"
}
