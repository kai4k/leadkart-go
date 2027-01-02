// Package contactperson is another person to reach at a lead's firm, besides the lead's own contact.
package contactperson

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// Field limits.
const (
	MaxNameChars  = 100
	MaxRoleChars  = 60
	maxEmailChars = 254
)

// ErrInvalid is returned for an input that breaks a contact's rules.
var ErrInvalid = errors.New("contactperson: invalid")

// MaxPerLead bounds a lead's contacts, the deactivated ones included: the list reads them all.
const MaxPerLead = 100

// ErrTooMany is returned when the lead already has [MaxPerLead] contacts.
var ErrTooMany = fieldcheck.Invalid(ErrInvalid, "name", "too_many_contacts", "a lead holds at most 100 contacts")

// ErrNotFound is returned when the lead has no such contact.
var ErrNotFound = errors.New("contactperson: not found")

// ID is the contact's primary key, a UUIDv7 string.
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Details are the editable fields. PhoneE164 and Email are optional.
type Details struct {
	Name, Role, PhoneE164, Email string
}

// Contact is the aggregate root. It is never removed, only deactivated.
type Contact struct {
	id        ID
	tenantID  tenancy.ID
	leadID    crmlead.ID
	details   Details
	active    bool
	createdAt time.Time
	updatedAt time.Time
}

// New adds an active contact to a lead.
func New(id ID, tenantID tenancy.ID, leadID crmlead.ID, d Details, at time.Time) (*Contact, error) {
	if id == "" || tenantID.IsZero() || leadID.IsZero() || at.IsZero() {
		return nil, fmt.Errorf("%w: id, tenant, lead and time required", ErrInvalid)
	}
	d, err := checked(d)
	if err != nil {
		return nil, err
	}
	return &Contact{id: id, tenantID: tenantID, leadID: leadID, details: d, active: true, createdAt: at, updatedAt: at}, nil
}

func checked(d Details) (Details, error) {
	var err error
	if d.Name, err = fieldcheck.Text(ErrInvalid, "name", strings.TrimSpace(d.Name), MaxNameChars, false); err != nil {
		return d, err
	}
	if d.Role, err = fieldcheck.Text(ErrInvalid, "role", strings.TrimSpace(d.Role), MaxRoleChars, true); err != nil {
		return d, err
	}
	if d.Email, err = fieldcheck.Text(ErrInvalid, "email", strings.TrimSpace(d.Email), maxEmailChars, true); err != nil {
		return d, err
	}
	if d.Email != "" && !strings.Contains(d.Email, "@") {
		return d, fieldcheck.Invalid(ErrInvalid, "email", "invalid_email", "email is not an address")
	}
	d.PhoneE164 = strings.TrimSpace(d.PhoneE164)
	if d.PhoneE164 != "" && !crmlead.IsIndianMobile(d.PhoneE164) {
		return d, fieldcheck.Invalid(ErrInvalid, "phone_e164", "invalid_phone", "phone_e164 must be +91 and ten digits")
	}
	return d, nil
}

// Update replaces the details and reports whether anything changed.
func (c *Contact) Update(d Details, at time.Time) (bool, error) {
	d, err := checked(d)
	if err != nil || d == c.details {
		return false, err
	}
	c.details, c.updatedAt = d, at
	return true, nil
}

// Deactivate reports whether the contact was active.
func (c *Contact) Deactivate(at time.Time) bool {
	if !c.active {
		return false
	}
	c.active, c.updatedAt = false, at
	return true
}

// Snapshot is the stored form.
type Snapshot struct {
	ID        ID
	TenantID  tenancy.ID
	LeadID    crmlead.ID
	Details   Details
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UnmarshalFromDB rebuilds a stored contact.
func UnmarshalFromDB(s Snapshot) *Contact {
	return &Contact{id: s.ID, tenantID: s.TenantID, leadID: s.LeadID, details: s.Details, active: s.Active, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt}
}

// Snapshot returns the stored form.
func (c *Contact) Snapshot() Snapshot {
	return Snapshot{ID: c.id, TenantID: c.tenantID, LeadID: c.leadID, Details: c.details, Active: c.active, CreatedAt: c.createdAt, UpdatedAt: c.updatedAt}
}

// Repository persists contacts.
type Repository interface {
	// Add stores a new contact. ErrTooMany when the lead already holds [MaxPerLead], adds at once included.
	Add(ctx context.Context, c *Contact) error
	// UpdateByID changes one contact of the lead. ErrNotFound when the lead has no such contact.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, id ID, update func(*Contact) (bool, error)) error
	// ListByLead is the lead's contacts, the deactivated ones included, oldest first.
	ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]*Contact, error)
}
