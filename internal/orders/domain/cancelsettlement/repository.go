package cancelsettlement

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — the order's cancel has no recorded settlement (still pending, or never cancelled).
var ErrNotFound = errors.New("cancelsettlement: not found")

// ErrAlreadyRecorded — the order's cancel has its settlement already (the (tenant, order) key).
var ErrAlreadyRecorded = errors.New("cancelsettlement: already recorded")

// Repository persists [Settlement]s. A settlement is written once and never changed or deleted.
//
// arch-test:append-only table=orders.order_cancel_settlements — an order's cancel is settled once; a redelivery reads it back (ADR 0086).
type Repository interface {
	// Add writes the settlement in the money transaction on ctx; a second one for an order is [ErrAlreadyRecorded].
	Add(ctx context.Context, s *Settlement) error
	// GetByID returns the settlement of the order's cancel, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, orderID ID) (*Settlement, error)
}
