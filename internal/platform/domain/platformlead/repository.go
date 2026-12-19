package platformlead

import (
	"context"
	"errors"
)

// ErrNotFound is returned when a lookup misses.
var ErrNotFound = errors.New("platformlead: not found")

// Repository persists PlatformLead aggregates and serves marketplace browse
// plus per-tenant purchased-lead reads.
type Repository interface {
	// Add persists a new lead. Write policy is platform-only (TxScopePlatform).
	Add(ctx context.Context, l *PlatformLead) error

	// UpdateByID loads, runs updateFn, persists, and drains events in one tx.
	UpdateByID(ctx context.Context, id ID, updateFn func(*PlatformLead) (bool, error)) error

	// GetByID returns the lead or [ErrNotFound]. The RLS SELECT policy
	// (unsold OR purchased-by-this-tenant OR platform) gates visibility.
	GetByID(ctx context.Context, id ID) (*PlatformLead, error)
}

// MobileFinder finds the leads that hold a mobile number: the leads that follow the number's do-not-contact mark.
type MobileFinder interface {
	// LeadIDsByMobile answers the ids of every lead holding the number, oldest first.
	LeadIDsByMobile(ctx context.Context, mobile string) ([]ID, error)
}

// PurchaseLeadFinder finds the lead a purchase is of: how an event that names only the purchase reaches the lead that owns it.
type PurchaseLeadFinder interface {
	// LeadIDByPurchase answers the lead of the purchase, or [ErrNotFound] when no purchase has the id.
	LeadIDByPurchase(ctx context.Context, id PurchaseID) (ID, error)
}
