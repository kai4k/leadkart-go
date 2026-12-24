// Package scheme is the x+y free quantity scheme: buy BuyQuantity of a product, get FreeQuantity free,
// for every customer or a named list, between two business days.
package scheme

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// The limits of a scheme.
const (
	MaxNameRunes = 120
	MaxQuantity  = 10_000
	MaxCustomers = 500
)

// Who a scheme is for.
const (
	AppliesAll       = "all"
	AppliesCustomers = "customers"
)

// A scheme's stored status, and the two more [Scheme.DisplayStatus] derives from the dates.
const (
	StatusActive   = "active"
	StatusInactive = "inactive"
	StatusUpcoming = "upcoming"
	StatusExpired  = "expired"
)

// ErrNotFound answers an unknown scheme.
var ErrNotFound = errors.New("scheme: not found")

// Errors of a change.
var (
	ErrInvalid         = errors.New("scheme: invalid")
	ErrVersionConflict = errors.New("scheme: changed by someone else")
)

// ID identifies a scheme.
type ID string

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Terms is what a scheme says. ProductID, SKU, ProductName and the two quantities are fixed at
// creation: a different offer is a new scheme, so a quoted line keeps meaning what it meant.
type Terms struct {
	Name         string
	ProductID    string
	SKU          string
	ProductName  string
	BuyQuantity  int32
	FreeQuantity int32
	AppliesTo    string
	CustomerIDs  []string // lead ids, only with AppliesCustomers
	ValidFrom    time.Time
	ValidTo      time.Time // zero: no end
}

// Scheme is the aggregate. Dates are business days at 00:00 UTC.
type Scheme struct {
	id        ID
	tenantID  tenancy.ID
	terms     Terms
	active    bool
	version   int64
	createdBy memberid.ID
	createdAt time.Time
	updatedBy memberid.ID
	updatedAt time.Time
}

// New makes an active scheme.
func New(id ID, tenantID tenancy.ID, t Terms, by memberid.ID, now time.Time) (*Scheme, error) {
	if id == "" || tenantID == "" || by == "" {
		return nil, fmt.Errorf("%w: id, tenant and author are required", ErrInvalid)
	}
	if t.ProductID == "" || t.SKU == "" {
		return nil, fmt.Errorf("%w: product is required", ErrInvalid)
	}
	if t.BuyQuantity < 1 || t.BuyQuantity > MaxQuantity || t.FreeQuantity < 1 || t.FreeQuantity > MaxQuantity {
		return nil, fmt.Errorf("%w: buy and free quantity must be 1..%d", ErrInvalid, MaxQuantity)
	}
	if t.ValidFrom.IsZero() {
		return nil, fmt.Errorf("%w: valid_from is required", ErrInvalid)
	}
	t, err := checked(t)
	if err != nil {
		return nil, err
	}
	return &Scheme{id: id, tenantID: tenantID, terms: t, active: true, version: 1, createdBy: by, createdAt: now}, nil
}

// checked normalizes and checks the terms a change may touch.
func checked(t Terms) (Terms, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > MaxNameRunes {
		return t, fmt.Errorf("%w: name must be 1..%d characters", ErrInvalid, MaxNameRunes)
	}
	if err := textlimit.NoNUL("name", t.Name); err != nil {
		return t, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !t.ValidTo.IsZero() && t.ValidTo.Before(t.ValidFrom) {
		return t, fmt.Errorf("%w: valid_to is before valid_from", ErrInvalid)
	}
	t.CustomerIDs = slices.Compact(slices.Sorted(slices.Values(t.CustomerIDs)))
	switch {
	case t.AppliesTo == AppliesAll && len(t.CustomerIDs) == 0:
	case t.AppliesTo == AppliesCustomers && len(t.CustomerIDs) > 0 && len(t.CustomerIDs) <= MaxCustomers:
	default:
		return t, fmt.Errorf("%w: applies_to is %q with no customers, or %q with 1..%d", ErrInvalid, AppliesAll, AppliesCustomers, MaxCustomers)
	}
	return t, nil
}

// Change is an edit of an existing scheme; a nil field is left as it is.
type Change struct {
	Name        *string
	ValidTo     *time.Time // a zero time removes the end
	AppliesTo   *string
	CustomerIDs []string // nil: keep the list
}

// apply lays the change over the terms.
func (c Change) apply(t Terms) Terms {
	if c.Name != nil {
		t.Name = *c.Name
	}
	if c.ValidTo != nil {
		t.ValidTo = *c.ValidTo
	}
	if c.AppliesTo != nil {
		t.AppliesTo = *c.AppliesTo
	}
	switch {
	case c.CustomerIDs != nil:
		t.CustomerIDs = c.CustomerIDs
	case t.AppliesTo == AppliesAll:
		t.CustomerIDs = nil
	}
	return t
}

// Change edits the scheme. It refuses with [ErrVersionConflict] when the caller read another version.
func (s *Scheme) Change(c Change, expectedVersion int64, by memberid.ID, now time.Time) error {
	if expectedVersion != s.version {
		return ErrVersionConflict
	}
	return s.replace(c.apply(s.terms), by, now)
}

func (s *Scheme) replace(next Terms, by memberid.ID, now time.Time) error {
	t, err := checked(next)
	if err != nil {
		return err
	}
	s.terms = t
	s.touch(by, now)
	return nil
}

// Activate offers the scheme again; false means it already was offered.
func (s *Scheme) Activate(by memberid.ID, now time.Time) bool { return s.turn(true, by, now) }

// Deactivate stops offering the scheme; false means it already was stopped.
func (s *Scheme) Deactivate(by memberid.ID, now time.Time) bool { return s.turn(false, by, now) }

func (s *Scheme) turn(active bool, by memberid.ID, now time.Time) bool {
	if s.active == active {
		return false
	}
	s.active = active
	s.touch(by, now)
	return true
}

func (s *Scheme) touch(by memberid.ID, now time.Time) {
	s.version++
	s.updatedBy, s.updatedAt = by, now
}

// AppliesOn reports whether the scheme is offered to the customer on the business day.
func (s *Scheme) AppliesOn(customerLeadID string, on time.Time) bool {
	return s.DisplayStatus(on) == StatusActive &&
		(s.terms.AppliesTo == AppliesAll || slices.Contains(s.terms.CustomerIDs, customerLeadID))
}

// FreeFor is the free units of an ordered quantity: whole multiples of the buy quantity only.
func (s *Scheme) FreeFor(quantity int32) int32 {
	if quantity <= 0 {
		return 0
	}
	free := int64(quantity/s.terms.BuyQuantity) * int64(s.terms.FreeQuantity)
	return int32(min(free, 1<<31-1)) //nolint:gosec // bounded above
}

// DisplayStatus is the status on a business day: the stored one, or upcoming / expired by the dates.
func (s *Scheme) DisplayStatus(on time.Time) string {
	switch {
	case !s.active:
		return StatusInactive
	case on.Before(s.terms.ValidFrom):
		return StatusUpcoming
	case !s.terms.ValidTo.IsZero() && on.After(s.terms.ValidTo):
		return StatusExpired
	}
	return StatusActive
}

// ID returns the scheme id.
func (s *Scheme) ID() ID { return s.id }

// TenantID returns the owning tenant.
func (s *Scheme) TenantID() tenancy.ID { return s.tenantID }

// Terms returns what the scheme says.
func (s *Scheme) Terms() Terms {
	t := s.terms
	t.CustomerIDs = slices.Clone(t.CustomerIDs)
	return t
}

// Status returns the stored status.
func (s *Scheme) Status() string {
	if s.active {
		return StatusActive
	}
	return StatusInactive
}

// Version returns the optimistic concurrency version.
func (s *Scheme) Version() int64 { return s.version }

// CreatedBy returns the author.
func (s *Scheme) CreatedBy() memberid.ID { return s.createdBy }

// CreatedAt returns when it was made.
func (s *Scheme) CreatedAt() time.Time { return s.createdAt }

// UpdatedBy returns who last changed it; empty when never changed.
func (s *Scheme) UpdatedBy() memberid.ID { return s.updatedBy }

// UpdatedAt returns when it was last changed; zero when never.
func (s *Scheme) UpdatedAt() time.Time { return s.updatedAt }

// Snapshot is a stored scheme.
type Snapshot struct {
	ID        ID
	TenantID  tenancy.ID
	Terms     Terms
	Active    bool
	Version   int64
	CreatedBy memberid.ID
	CreatedAt time.Time
	UpdatedBy memberid.ID
	UpdatedAt time.Time
}

// UnmarshalFromDB rehydrates a scheme without validating.
func UnmarshalFromDB(s Snapshot) *Scheme {
	return &Scheme{id: s.ID, tenantID: s.TenantID, terms: s.Terms, active: s.Active, version: s.Version,
		createdBy: s.CreatedBy, createdAt: s.CreatedAt, updatedBy: s.UpdatedBy, updatedAt: s.UpdatedAt}
}
