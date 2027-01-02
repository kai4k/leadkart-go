// Package campaign is a named list of leads a company works through, and what came of it.
package campaign

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid is returned when a constructor invariant is violated.
var ErrInvalid = errors.New("campaign: invalid")

var (
	// ErrNotFound is returned when the company has no such campaign.
	ErrNotFound = errors.New("campaign: not found")
	// ErrClosed is returned when a lead is added to a closed campaign.
	ErrClosed = errors.New("campaign: closed")
)

// The bounds of a campaign.
const (
	MaxNameChars   = 100
	MaxLeadsPerAdd = 200
)

// ID names a campaign.
type ID string

// Campaign is a tagged target list; its leads are rows of their own.
type Campaign struct {
	id        ID
	tenantID  tenancy.ID
	name      string
	createdBy string
	createdAt time.Time
	closedAt  time.Time
}

// New starts a campaign.
func New(id ID, tenantID tenancy.ID, name, createdByMembershipID string, now time.Time) (*Campaign, error) {
	name, err := fieldcheck.Text(ErrInvalid, "name", name, MaxNameChars, false)
	if err != nil {
		return nil, err
	}
	for field, v := range map[string]string{"id": string(id), "tenant_id": tenantID.String(), "created_by_membership_id": createdByMembershipID} {
		if err := fieldcheck.UUID(ErrInvalid, field, v); err != nil {
			return nil, err
		}
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	return &Campaign{id: id, tenantID: tenantID, name: name, createdBy: createdByMembershipID, createdAt: now}, nil
}

// UnmarshalFromDB rehydrates a stored campaign.
func UnmarshalFromDB(id ID, tenantID tenancy.ID, name, createdBy string, createdAt, closedAt time.Time) *Campaign {
	return &Campaign{id: id, tenantID: tenantID, name: name, createdBy: createdBy, createdAt: createdAt, closedAt: closedAt}
}

// CanTake is nil while leads may be added.
func (c *Campaign) CanTake() error {
	if !c.closedAt.IsZero() {
		return ErrClosed
	}
	return nil
}

// Close ends the campaign and reports whether it was open.
func (c *Campaign) Close(now time.Time) bool {
	if !c.closedAt.IsZero() {
		return false
	}
	c.closedAt = now
	return true
}

// ID is the campaign's identity.
func (c *Campaign) ID() ID { return c.id }

// TenantID is the company.
func (c *Campaign) TenantID() tenancy.ID { return c.tenantID }

// Name is what staff call it.
func (c *Campaign) Name() string { return c.name }

// CreatedByMembershipID is who started it.
func (c *Campaign) CreatedByMembershipID() string { return c.createdBy }

// CreatedAt is when it started.
func (c *Campaign) CreatedAt() time.Time { return c.createdAt }

// ClosedAt is when it ended; zero while open.
func (c *Campaign) ClosedAt() time.Time { return c.closedAt }
