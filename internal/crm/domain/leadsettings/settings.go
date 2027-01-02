// Package leadsettings is how a company works its leads: when a converted lead is mature, its public enquiry form and the
// custom fields it keeps on a lead.
package leadsettings

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid is returned when a constructor invariant is violated.
var ErrInvalid = errors.New("lead settings: invalid")

var (
	// ErrNotFound is returned when the company, or the web form key, has no settings.
	ErrNotFound = errors.New("lead settings: not found")
	// ErrExists is returned when a second first save races the first.
	ErrExists = errors.New("lead settings: already exists")
)

// The bounds of the settings.
const (
	DefaultMatureAfterDays = 30
	MaxMatureAfterDays     = 3650
	MaxCustomFields        = 20
	MaxFieldLabelChars     = 40
	MaxFormTitleChars      = 100
)

// CustomField is a field the company keeps on its leads. A field is turned off, never removed: leads hold values under its id.
type CustomField struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

// Input is the settings as staff write them; a custom field with no id is a new one.
type Input struct {
	MatureAfterDays int
	WebFormEnabled  bool
	WebFormTitle    string
	CustomFields    []CustomField
}

// Settings is a company's lead settings, one each.
type Settings struct {
	tenantID  tenancy.ID
	values    Values
	updatedAt time.Time
	updatedBy string
	version   int
}

// Values are the stored settings; an empty WebFormKey is a form that is off.
type Values struct {
	MatureAfterDays int
	WebFormKey      string
	WebFormTitle    string
	CustomFields    []CustomField
}

// New is the settings of a company that never saved any.
func New(tenantID tenancy.ID) (*Settings, error) {
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", tenantID.String()); err != nil {
		return nil, err
	}
	return &Settings{tenantID: tenantID, values: Values{MatureAfterDays: DefaultMatureAfterDays}}, nil
}

// UnmarshalFromDB rehydrates stored settings.
func UnmarshalFromDB(tenantID tenancy.ID, v Values, updatedAt time.Time, updatedBy string, version int) *Settings {
	return &Settings{tenantID: tenantID, values: v, updatedAt: updatedAt, updatedBy: updatedBy, version: version}
}

// Replace sets the settings to in. newID makes the id of a new custom field and the key of a form being turned on; a form
// keeps its key while it stays on, so turning it off and on again retires the old address.
func (s *Settings) Replace(in Input, newID func() string, by string, now time.Time) error {
	if in.MatureAfterDays < 1 || in.MatureAfterDays > MaxMatureAfterDays {
		return fieldcheck.Invalid(ErrInvalid, "mature_after_days", "out_of_range", "mature_after_days must be 1 to %d", MaxMatureAfterDays)
	}
	title, err := fieldcheck.Text(ErrInvalid, "web_form_title", in.WebFormTitle, MaxFormTitleChars, !in.WebFormEnabled)
	if err != nil {
		return err
	}
	fields, err := s.replaceFields(in.CustomFields, newID)
	if err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, "updated_by_membership_id", by); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	key := s.values.WebFormKey
	switch {
	case !in.WebFormEnabled:
		key = ""
	case key == "":
		key = newID()
	}
	s.values = Values{MatureAfterDays: in.MatureAfterDays, WebFormKey: key, WebFormTitle: title, CustomFields: fields}
	s.updatedAt, s.updatedBy = now, by
	s.version++
	return nil
}

func (s *Settings) replaceFields(in []CustomField, newID func() string) ([]CustomField, error) {
	if len(in) > MaxCustomFields {
		return nil, fieldcheck.Invalid(ErrInvalid, "custom_fields", "too_many", "at most %d custom fields", MaxCustomFields)
	}
	out := make([]CustomField, 0, len(in))
	for i, f := range in {
		at := fmt.Sprintf("custom_fields[%d]", i)
		label, err := fieldcheck.Text(ErrInvalid, at+".label", f.Label, MaxFieldLabelChars, false)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(o CustomField) bool { return strings.EqualFold(o.Label, label) }) {
			return nil, fieldcheck.Invalid(ErrInvalid, at+".label", "duplicate", "two fields are called %q", label)
		}
		switch {
		case f.ID == "":
			f.ID = newID()
		case !s.hasField(f.ID) || slices.ContainsFunc(out, func(o CustomField) bool { return o.ID == f.ID }):
			return nil, fieldcheck.Invalid(ErrInvalid, at+".id", "invalid_id", "id is not a field of this company, or is named twice")
		}
		out = append(out, CustomField{ID: f.ID, Label: label, Active: f.Active})
	}
	for _, have := range s.values.CustomFields {
		if !slices.ContainsFunc(out, func(o CustomField) bool { return o.ID == have.ID }) {
			return nil, fieldcheck.Invalid(ErrInvalid, "custom_fields", "required", "field %q cannot be removed: turn it off", have.Label)
		}
	}
	return out, nil
}

func (s *Settings) hasField(id string) bool {
	return slices.ContainsFunc(s.values.CustomFields, func(f CustomField) bool { return f.ID == id })
}

// CheckValues refuses a lead value for a field the company does not have, or has turned off. Clearing ("") is always allowed
// for a field it has.
func (s *Settings) CheckValues(values map[string]string) error {
	for id, v := range values {
		i := slices.IndexFunc(s.values.CustomFields, func(f CustomField) bool { return f.ID == id })
		if i < 0 || (v != "" && !s.values.CustomFields[i].Active) {
			return fieldcheck.Invalid(ErrInvalid, "custom_fields", "unknown_field", "custom field %q is not one of the company's active fields", id)
		}
	}
	return nil
}

// TenantID is the company.
func (s *Settings) TenantID() tenancy.ID { return s.tenantID }

// Values are the settings to store.
func (s *Settings) Values() Values { return s.values }

// MatureAfterDays is how many days after conversion a lead is mature, and how often it is then followed up.
func (s *Settings) MatureAfterDays() int { return s.values.MatureAfterDays }

// WebFormKey is the public form's address; "" when the form is off.
func (s *Settings) WebFormKey() string { return s.values.WebFormKey }

// WebFormTitle is the heading of the public form.
func (s *Settings) WebFormTitle() string { return s.values.WebFormTitle }

// CustomFields are the company's lead fields, in the order staff set.
func (s *Settings) CustomFields() []CustomField { return slices.Clone(s.values.CustomFields) }

// UpdatedAt is when the settings were last saved; zero when never.
func (s *Settings) UpdatedAt() time.Time { return s.updatedAt }

// UpdatedByMembershipID is who saved them last; "" when never.
func (s *Settings) UpdatedByMembershipID() string { return s.updatedBy }

// Version counts the saves; 0 is a company that never saved any.
func (s *Settings) Version() int { return s.version }
