package druglicence

import (
	"errors"
	"slices"
	"time"
)

// Form is the form of a licence under the Drugs and Cosmetics Rules 1945 (20B and 21B wholesale,
// 25 and 28 manufacturing).
type Form string

// Forms is the closed set of forms a licence may name.
var Forms = []Form{"20B", "21B", "20C", "21C", "20D", "21D", "20G", "21G", "25", "28"}

// MaxFormsPerLicence bounds the forms one licence number covers.
const MaxFormsPerLicence = 4

// The refusals of a licence's forms and validity.
var (
	ErrFormsRequired     = errors.New("druglicence: a form is required")
	ErrFormsTooMany      = errors.New("druglicence: too many forms")
	ErrFormUnknown       = errors.New("druglicence: unknown form")
	ErrFormDuplicate     = errors.New("druglicence: a form is named twice")
	ErrValidToBeforeFrom = errors.New("druglicence: valid to is before valid from")
)

// ParseForm reads one form as printed on the licence.
func ParseForm(s string) (Form, bool) {
	f := Form(s)
	return f, slices.Contains(Forms, f)
}

// ParseForms reads a licence's forms: one to [MaxFormsPerLicence], no form twice, in the order given.
func ParseForms(ss []string) ([]Form, error) {
	switch {
	case len(ss) == 0:
		return nil, ErrFormsRequired
	case len(ss) > MaxFormsPerLicence:
		return nil, ErrFormsTooMany
	}
	forms := make([]Form, 0, len(ss))
	for _, s := range ss {
		f, ok := ParseForm(s)
		if !ok {
			return nil, ErrFormUnknown
		}
		if slices.Contains(forms, f) {
			return nil, ErrFormDuplicate
		}
		forms = append(forms, f)
	}
	return forms, nil
}

// Validity is the days a licence is in force: from ValidFrom to ValidTo, both included; a nil ValidTo
// has no end (a licence kept in force by its retention fee). Both are date-only values (midnight UTC).
type Validity struct {
	ValidFrom time.Time
	ValidTo   *time.Time
}

// NewValidity refuses an end before the start.
func NewValidity(from time.Time, to *time.Time) (Validity, error) {
	if to != nil && to.Before(from) {
		return Validity{}, ErrValidToBeforeFrom
	}
	return Validity{ValidFrom: from, ValidTo: to}, nil
}

// Covers reports whether the licence is in force on day (a date-only value).
func (v Validity) Covers(day time.Time) bool {
	return !day.Before(v.ValidFrom) && (v.ValidTo == nil || !day.After(*v.ValidTo))
}
