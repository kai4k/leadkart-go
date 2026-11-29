package goodsreceipt

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no goods receipt for the (tenant, id) pair (404).
var ErrNotFound = errors.New("goodsreceipt: not found")

// Repository persists [GoodsReceipt] aggregates.
type Repository interface {
	// Add persists a new receipt and drains its events.
	Add(ctx context.Context, g *GoodsReceipt) error

	// GetByID returns the receipt or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*GoodsReceipt, error)

	// UpdateByID row-locks the receipt, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*GoodsReceipt) (bool, error)) error
}
