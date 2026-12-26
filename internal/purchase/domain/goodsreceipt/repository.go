package goodsreceipt

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrNotFound — no goods receipt for the (tenant, id) pair (404).
var ErrNotFound = errors.New("goodsreceipt: not found")

// Repository persists [GoodsReceipt] aggregates.
type Repository interface {
	// Add persists a new receipt and drains its events.
	Add(ctx context.Context, g *GoodsReceipt) error

	// GetByID returns the receipt or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*GoodsReceipt, error)

	// GetByIDs returns those of the receipts that exist, in no order; an id with none is left out.
	GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []ID) ([]*GoodsReceipt, error)

	// UpdateByID row-locks the receipt, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*GoodsReceipt) (bool, error)) error

	// GetBooking answers the receipt that already booked any of the delivered lines (lineKeys) of the
	// supplier's challan (refKey), as its number sequence, and whether one did: the early answer of the
	// duplicate guard. Add's unique key stays the final guard ([*DuplicateError]).
	GetBooking(ctx context.Context, tenantID tenancy.ID, supplierID, refKey string, lineKeys []string) (numberSeq int64, found bool, err error)

	// ListReceivedWithBatch returns the supplier's received receipts that took stock into the Inventory
	// batch or into one of sources (batches re-batched into it), those with the batch itself first, then the
	// newest first: the receipt lines a return to the supplier draws on.
	ListReceivedWithBatch(ctx context.Context, tenantID tenancy.ID, supplierID, batchID string, sources ...string) ([]*GoodsReceipt, error)
}
