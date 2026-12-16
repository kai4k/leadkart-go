package receipt

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no receipt for the (tenant, id) pair (404).
var ErrNotFound = errors.New("receipt: not found")

// ErrDuplicateReference — the company has a receipt with this non-empty reference already (422
// payment_duplicate_reference). A transfer's reference (the source order's number) is exempt.
var ErrDuplicateReference = errors.New("receipt: reference already recorded")

// Repository persists [Receipt] aggregates. A receipt's facts are written once; only its on-account and refunded
// amounts, its earmark and its cancellation move later.
type Repository interface {
	// Add persists a new receipt and drains its events; a duplicate reference is [ErrDuplicateReference].
	Add(ctx context.Context, r *Receipt) error

	// GetByID returns the receipt or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Receipt, error)

	// GetByIDs returns the receipts named that are there, unlocked, in id order, in one read.
	GetByIDs(ctx context.Context, tenantID tenant.ID, ids []ID) ([]*Receipt, error)

	// UpdateByID row-locks the receipt (FOR NO KEY UPDATE, under the customer's money lock), runs mutator,
	// persists its amounts, earmark, cancellation and version and drains events when it returns (true, nil);
	// (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Receipt) (bool, error)) error

	// ListEarmarkedByOrder returns the ids of the order's receipts still earmarked (pending or held, not
	// cancelled), in id order.
	ListEarmarkedByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]ID, error)

	// GetHeldPaiseOfOrder is the money the order holds as its token: the sum of the amounts of its held receipts.
	GetHeldPaiseOfOrder(ctx context.Context, tenantID tenant.ID, orderID string) (int64, error)
}
