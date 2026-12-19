// Package companylicence is one of a company's drug licences (Drugs and Cosmetics Rules 1945): its forms,
// number, issuing state and validity. A company keeps several; none is ever deleted (ADR 0071), a
// surrendered or cancelled one is made inactive.
package companylicence

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxPerCompany is how many licences, inactive ones included, one company may keep.
const MaxPerCompany = 20

// ErrInvalid refuses a licence whose values do not pass.
var ErrInvalid = errs.New(errs.KindInvalidInput, "drug_licence", "invalid drug licence")

// ErrNotFound means there is no such licence in the company.
var ErrNotFound = errs.New(errs.KindNotFound, "drug_licence", "drug licence not found")

// ErrDuplicate means the company already keeps the number.
var ErrDuplicate = errs.New(errs.KindAlreadyExists, "drug_licence", "the company already has a licence with this number")

// ErrLimit means the company keeps [MaxPerCompany] licences already.
var ErrLimit = errs.New(errs.KindInvalidInput, "drug_licence", "the company has the most drug licences it may keep")

// ErrVersionConflict means the edit was made against a stale version.
var ErrVersionConflict = errs.New(errs.KindConflict, "drug_licence", "the drug licence was changed by someone else; reload and try again")

// ID is a licence's key.
type ID string

// ParseID reads an ID; anything but a UUID is [ErrNotFound], the answer of a licence that is not there.
func ParseID(raw string) (ID, error) {
	u, err := uuid.Parse(raw)
	if err != nil {
		return "", ErrNotFound
	}
	return ID(u.String()), nil
}

// String returns the UUID.
func (i ID) String() string { return string(i) }

// Author is who recorded the licence: a member of the company, or LeadKart's operator person.
type Author struct {
	MembershipID     membership.ID
	OperatorPersonID string
}

// Fields is what a licence states, as a request carries it.
type Fields struct {
	Forms            []string
	Number           string
	IssuingStateCode string // GST code of a current state or union territory
	ValidFrom        time.Time
	ValidTo          *time.Time // nil: no end
}

// Licence is the aggregate.
type Licence struct {
	id        ID
	tenantID  tenant.ID
	forms     []druglicence.Form
	number    druglicence.Number
	state     string
	validity  druglicence.Validity
	active    bool
	version   int64
	createdAt time.Time
	updatedAt time.Time
	createdBy Author
}

// New records an active licence.
func New(id ID, tenantID tenant.ID, f Fields, by Author, now time.Time) (*Licence, error) {
	if id == "" || tenantID.IsZero() {
		return nil, errors.Join(ErrInvalid, errors.New("id and tenant id are required"))
	}
	if (by.MembershipID.IsZero()) == (by.OperatorPersonID == "") {
		return nil, errors.Join(ErrInvalid, errors.New("exactly one author is required"))
	}
	l := &Licence{
		id: id, tenantID: tenantID, active: true, version: 1,
		createdAt: now, updatedAt: now, createdBy: by,
	}
	if err := l.set(f); err != nil {
		return nil, err
	}
	return l, nil
}

// Snapshot is a stored licence, for rehydration.
type Snapshot struct {
	ID               ID
	TenantID         tenant.ID
	Forms            []string
	Number           string
	IssuingStateCode string
	ValidFrom        time.Time
	ValidTo          *time.Time
	Active           bool
	Version          int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
	CreatedBy        Author
}

// UnmarshalFromDB rebuilds a stored licence without re-checking it.
func UnmarshalFromDB(s Snapshot) *Licence {
	forms := make([]druglicence.Form, len(s.Forms))
	for i, f := range s.Forms {
		forms[i] = druglicence.Form(f)
	}
	return &Licence{
		id: s.ID, tenantID: s.TenantID, forms: forms, number: druglicence.FromStored(s.Number), state: s.IssuingStateCode,
		validity: druglicence.Validity{ValidFrom: s.ValidFrom, ValidTo: s.ValidTo},
		active:   s.Active, version: s.Version, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy,
	}
}

// set checks every field before changing any.
func (l *Licence) set(f Fields) error {
	forms, err := druglicence.ParseForms(f.Forms)
	if err != nil {
		return formsRefusal(err)
	}
	raw := strings.TrimSpace(f.Number)
	if raw == "" {
		return refuse("number", humantext.CodeRequired)
	}
	number, err := druglicence.New(raw)
	if err != nil {
		return refuse("number", "invalid")
	}
	if !gststate.IsCurrentCode(f.IssuingStateCode) {
		return refuse("issuing_state_code", "invalid")
	}
	if f.ValidFrom.IsZero() {
		return refuse("valid_from", humantext.CodeRequired)
	}
	validity, err := druglicence.NewValidity(f.ValidFrom, f.ValidTo)
	if err != nil {
		return refuse("valid_to", "before_valid_from")
	}
	l.forms, l.number, l.state, l.validity = forms, number, f.IssuingStateCode, validity
	return nil
}

func refuse(field, code string) error {
	return fieldcheck.Invalid(ErrInvalid, field, code, "%s is %s", field, code)
}

func formsRefusal(err error) error {
	switch {
	case errors.Is(err, druglicence.ErrFormsRequired):
		return refuse("forms", humantext.CodeRequired)
	case errors.Is(err, druglicence.ErrFormDuplicate):
		return refuse("forms", "duplicate")
	default:
		return refuse("forms", "invalid")
	}
}

// Edit replaces what the licence states.
func (l *Licence) Edit(f Fields, now time.Time) error {
	if err := l.set(f); err != nil {
		return err
	}
	l.touch(now)
	return nil
}

// Deactivate takes the licence out of use; false when it already is.
func (l *Licence) Deactivate(now time.Time) bool { return l.setActive(false, now) }

// Activate puts the licence back in use; false when it already is.
func (l *Licence) Activate(now time.Time) bool { return l.setActive(true, now) }

func (l *Licence) setActive(active bool, now time.Time) bool {
	if l.active == active {
		return false
	}
	l.active = active
	l.touch(now)
	return true
}

func (l *Licence) touch(now time.Time) {
	l.version++
	l.updatedAt = now
}

// ExpectVersion refuses an edit made against a stale version.
func (l *Licence) ExpectVersion(expected int64) error {
	if expected != l.version {
		return ErrVersionConflict
	}
	return nil
}

// ValidOn reports whether the licence is active and in force on day (a date-only value).
func (l *Licence) ValidOn(day time.Time) bool { return l.active && l.validity.Covers(day) }

// ID returns the key.
func (l *Licence) ID() ID { return l.id }

// TenantID returns the company.
func (l *Licence) TenantID() tenant.ID { return l.tenantID }

// Forms returns a copy of the forms.
func (l *Licence) Forms() []druglicence.Form { return slices.Clone(l.forms) }

// Number returns the licence number.
func (l *Licence) Number() druglicence.Number { return l.number }

// IssuingStateCode returns the GST code of the issuing state.
func (l *Licence) IssuingStateCode() string { return l.state }

// Validity returns the days the licence is in force.
func (l *Licence) Validity() druglicence.Validity { return l.validity }

// Active reports whether the licence is in use.
func (l *Licence) Active() bool { return l.active }

// Version counts the changes; an edit sends it back as expected_version.
func (l *Licence) Version() int64 { return l.version }

// CreatedAt returns when the licence was recorded.
func (l *Licence) CreatedAt() time.Time { return l.createdAt }

// UpdatedAt returns when it last changed.
func (l *Licence) UpdatedAt() time.Time { return l.updatedAt }

// CreatedBy returns who recorded it.
func (l *Licence) CreatedBy() Author { return l.createdBy }
