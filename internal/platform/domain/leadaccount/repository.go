package leadaccount

import (
	"context"
	"errors"
)

// ErrNotFound reports that the company has no lead account.
var ErrNotFound = errors.New("leadaccount: not found")

// ErrExists reports that the company already has its account (a concurrent or replayed Add won); nothing is written.
var ErrExists = errors.New("leadaccount: already exists")

// ErrEntryNotFound reports that the account holds no ledger entry for the purchase: it has not answered it.
var ErrEntryNotFound = errors.New("leadaccount: no ledger entry for this purchase")

// ErrEntryExists reports that the account already holds a ledger entry for this purchase: it was answered before (charged or declined). It is
// a replay, and nothing is written, the account row included.
var ErrEntryExists = errors.New("leadaccount: ledger entry already recorded for this purchase")

// Repository persists lead accounts. The account is one aggregate under one lock: UpdateByID takes its row
// lock, so two purchases of one company charge in turn (ADR 0059; one aggregate per transaction, owner 2026-12-15).
type Repository interface {
	// GetByTenant returns the company's account or [ErrNotFound].
	GetByTenant(ctx context.Context, tenantID TenantID) (*LeadAccount, error)

	// Add stores a company's first account and drains its events; [ErrExists] when it already has one.
	Add(ctx context.Context, a *LeadAccount) error

	// GetEntryByPurchase returns the account's recorded answer for a purchase, or [ErrEntryNotFound]. It is what a request delivered again
	// repeats: the answer is final and never recomputed.
	GetEntryByPurchase(ctx context.Context, tenantID TenantID, purchaseID string) (Entry, error)

	// UpdateByID locks the company's account, runs updateFn and, on (true, nil), stores it, appends its
	// pulled entries and drains its events. (false, nil) writes nothing; an error is returned as is and nothing is
	// written. [ErrNotFound] when there is no account; [ErrEntryExists] when an appended entry is already recorded
	// (nothing written).
	UpdateByID(ctx context.Context, tenantID TenantID, updateFn func(a *LeadAccount) (bool, error)) error
}
