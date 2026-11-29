package goodsreceipt

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every goods-receipt domain event satisfies.
type Event interface{ isGoodsReceiptEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionPosted = "posted"
	ActionBilled = "billed"
)

// ChangedEvent fires when a receipt is posted and when a bill takes part of it.
type ChangedEvent struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	Action     string
	At         time.Time
}

func (ChangedEvent) isGoodsReceiptEvent() {}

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
