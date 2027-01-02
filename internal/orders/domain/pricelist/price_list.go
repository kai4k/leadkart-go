// Package pricelist is a dated list of sale rates: one for the PTR tier, one for the PTS tier, or one
// customer's own. Dates are business days at 00:00 UTC.
package pricelist

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// Limits of a list.
const (
	MaxNameRunes = 120
	// MaxItemsPerWrite bounds one write of items.
	MaxItemsPerWrite = 1000
)

// Who a list prices for.
const (
	TierPTR   = "ptr"
	TierPTS   = "pts"
	TierParty = "party"
)

// A list's stored status (draft, active) and the two more [List.DisplayStatus] derives from the dates.
const (
	StatusDraft    = "draft"
	StatusActive   = "active"
	StatusUpcoming = "upcoming"
	StatusExpired  = "expired"
)

// ErrNotFound and the rest are the errors of a list.
var ErrNotFound = errors.New("price list: not found")

// ErrInvalid means a write breaks a rule of a list.
var ErrInvalid = errors.New("price list: invalid")

// ErrVersionConflict means the list moved since it was read.
var ErrVersionConflict = errors.New("price list: changed by someone else")

// ErrFrozen means a started list takes no such change.
var ErrFrozen = errors.New("price list: it has started: only its end date can change")

// ErrOverlap means another active list covers the same days.
var ErrOverlap = errors.New("price list: another active list covers these days")

// ID identifies a price list.
type ID string

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Terms is what a list says about itself. Tier and LeadID are fixed at creation.
type Terms struct {
	Name      string
	Tier      string
	LeadID    string // the customer, only with TierParty
	ValidFrom time.Time
	ValidTo   time.Time // zero: no end
}

// Item is one product's rate on a list.
type Item struct {
	ProductID   string
	SKU         string
	ProductName string
	RatePaise   int64 // 0 takes the product off the list
}

// Check refuses a negative rate.
func (i Item) Check() error {
	if i.ProductID == "" || i.RatePaise < 0 {
		return fmt.Errorf("%w: a product and a rate of 0 or more are required", ErrInvalid)
	}
	return nil
}

// List is the aggregate; its items are stored beside it and written under [List.EditItems].
type List struct {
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

// New makes a draft list.
func New(id ID, tenantID tenancy.ID, t Terms, by memberid.ID, now time.Time) (*List, error) {
	if id == "" || tenantID == "" || by == "" {
		return nil, fmt.Errorf("%w: id, tenant and author are required", ErrInvalid)
	}
	switch t.Tier {
	case TierPTR, TierPTS:
		if t.LeadID != "" {
			return nil, fmt.Errorf("%w: only a party list names a customer", ErrInvalid)
		}
	case TierParty:
		if t.LeadID == "" {
			return nil, fmt.Errorf("%w: a party list needs a customer", ErrInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: tier is ptr, pts or party", ErrInvalid)
	}
	t, err := checked(t)
	if err != nil {
		return nil, err
	}
	return &List{id: id, tenantID: tenantID, terms: t, version: 1, createdBy: by, createdAt: now}, nil
}

func checked(t Terms) (Terms, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > MaxNameRunes {
		return t, fmt.Errorf("%w: name must be 1..%d characters", ErrInvalid, MaxNameRunes)
	}
	if err := textlimit.NoNUL("name", t.Name); err != nil {
		return t, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if t.ValidFrom.IsZero() {
		return t, fmt.Errorf("%w: valid_from is required", ErrInvalid)
	}
	if !t.ValidTo.IsZero() && t.ValidTo.Before(t.ValidFrom) {
		return t, fmt.Errorf("%w: valid_to is before valid_from", ErrInvalid)
	}
	return t, nil
}

// Frozen reports whether the list has started, so that it may have priced a line.
func (l *List) Frozen(today time.Time) bool { return l.active && !today.Before(l.terms.ValidFrom) }

// Change is an edit; a nil field is left as it is.
type Change struct {
	Name      *string
	ValidFrom *time.Time
	ValidTo   *time.Time // a zero time removes the end
}

// Change edits the list; a started list takes a new end date only.
func (l *List) Change(c Change, expectedVersion int64, today time.Time, by memberid.ID, now time.Time) error {
	if expectedVersion != l.version {
		return ErrVersionConflict
	}
	next := l.terms
	if c.Name != nil {
		next.Name = *c.Name
	}
	if c.ValidFrom != nil {
		next.ValidFrom = *c.ValidFrom
	}
	if c.ValidTo != nil {
		next.ValidTo = *c.ValidTo
	}
	if l.Frozen(today) && (next.Name != l.terms.Name || !next.ValidFrom.Equal(l.terms.ValidFrom)) {
		return ErrFrozen
	}
	next, err := checked(next)
	if err != nil {
		return err
	}
	l.terms = next
	l.touch(by, now)
	return nil
}

// EditItems admits a write of items and moves the version.
func (l *List) EditItems(expectedVersion int64, today time.Time, by memberid.ID, now time.Time) error {
	if expectedVersion != l.version {
		return ErrVersionConflict
	}
	if l.Frozen(today) {
		return ErrFrozen
	}
	l.touch(by, now)
	return nil
}

// Activate puts a draft list in use from its start date.
func (l *List) Activate(expectedVersion int64, by memberid.ID, now time.Time) error {
	return l.turn(true, expectedVersion, by, now)
}

// Withdraw returns a list that has not started to draft.
func (l *List) Withdraw(expectedVersion int64, today time.Time, by memberid.ID, now time.Time) error {
	if l.Frozen(today) {
		return ErrFrozen
	}
	return l.turn(false, expectedVersion, by, now)
}

func (l *List) turn(active bool, expectedVersion int64, by memberid.ID, now time.Time) error {
	if expectedVersion != l.version {
		return ErrVersionConflict
	}
	if l.active != active {
		l.active = active
		l.touch(by, now)
	}
	return nil
}

func (l *List) touch(by memberid.ID, now time.Time) {
	l.version++
	l.updatedBy, l.updatedAt = by, now
}

// DisplayStatus is the status on a business day.
func (l *List) DisplayStatus(on time.Time) string {
	switch {
	case !l.active:
		return StatusDraft
	case on.Before(l.terms.ValidFrom):
		return StatusUpcoming
	case !l.terms.ValidTo.IsZero() && on.After(l.terms.ValidTo):
		return StatusExpired
	}
	return StatusActive
}

// ID returns the list id.
func (l *List) ID() ID { return l.id }

// TenantID returns the owning tenant.
func (l *List) TenantID() tenancy.ID { return l.tenantID }

// Terms returns what the list says.
func (l *List) Terms() Terms { return l.terms }

// Status returns the stored status.
func (l *List) Status() string {
	if l.active {
		return StatusActive
	}
	return StatusDraft
}

// Version returns the optimistic concurrency version.
func (l *List) Version() int64 { return l.version }

// CreatedBy returns the author.
func (l *List) CreatedBy() memberid.ID { return l.createdBy }

// CreatedAt returns when it was made.
func (l *List) CreatedAt() time.Time { return l.createdAt }

// UpdatedBy returns who last changed it; empty when never changed.
func (l *List) UpdatedBy() memberid.ID { return l.updatedBy }

// UpdatedAt returns when it was last changed; zero when never.
func (l *List) UpdatedAt() time.Time { return l.updatedAt }

// Snapshot is a stored list.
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

// UnmarshalFromDB rehydrates a list without validating.
func UnmarshalFromDB(s Snapshot) *List {
	return &List{id: s.ID, tenantID: s.TenantID, terms: s.Terms, active: s.Active, version: s.Version,
		createdBy: s.CreatedBy, createdAt: s.CreatedAt, updatedBy: s.UpdatedBy, updatedAt: s.UpdatedAt}
}

// Repository persists [List] aggregates and their items.
type Repository interface {
	// Add persists a new list with its items.
	Add(ctx context.Context, l *List, items []Item) error

	// GetByID returns the list, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*List, error)

	// ListItems returns the list's products and rates, by SKU.
	ListItems(ctx context.Context, tenantID tenancy.ID, id ID) ([]Item, error)

	// UpdateByID runs mutator against the row-locked list, then writes the items; an overlapping
	// active list is [ErrOverlap].
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, items []Item, mutator func(*List) error) error
}

// Rate is one product's rate and the list it came from.
type Rate struct {
	ListID    ID
	RatePaise int64
}

// InForce is what the lists say to one customer on one day.
type InForce struct {
	Tier  string          // the customer's tier, ptr unless set to pts
	Rates map[string]Rate // by product id: the party list's rate, else the tier list's
}
