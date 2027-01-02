// Package webenquiry is what a stranger sends through a company's public enquiry form.
package webenquiry

import (
	"errors"
	"regexp"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

// ErrInvalid is returned for a submission the form refuses.
var ErrInvalid = errors.New("web enquiry: invalid")

// The bounds of a submission.
const (
	MaxNameChars    = 100
	MaxCityChars    = 100
	MaxMessageChars = 1000
)

var (
	mobile  = regexp.MustCompile(`^\+91[0-9]{10}$`)
	pincode = regexp.MustCompile(`^[1-9][0-9]{5}$`)
)

// Submission is the form's fields.
type Submission struct {
	Name    string
	Phone   string
	City    string
	Pincode string
	Message string
	// Consent is the sender agreeing to be contacted.
	Consent bool
}

// Validate is the submission trimmed, or the refusal of its first bad field.
func (s Submission) Validate() (Submission, error) {
	var err error
	if s.Name, err = fieldcheck.Text(ErrInvalid, "contact_name", s.Name, MaxNameChars, false); err != nil {
		return s, err
	}
	if !mobile.MatchString(s.Phone) {
		return s, fieldcheck.Invalid(ErrInvalid, "phone", "invalid", "phone must be +91 and 10 digits")
	}
	if !pincode.MatchString(s.Pincode) {
		return s, fieldcheck.Invalid(ErrInvalid, "pincode", "invalid", "pincode must be 6 digits")
	}
	if s.City, err = fieldcheck.Text(ErrInvalid, "city", s.City, MaxCityChars, true); err != nil {
		return s, err
	}
	if s.Message, err = fieldcheck.Text(ErrInvalid, "message", s.Message, MaxMessageChars, true); err != nil {
		return s, err
	}
	if !s.Consent {
		return s, fieldcheck.Invalid(ErrInvalid, "consent", "required", "consent to be contacted is required")
	}
	return s, nil
}
