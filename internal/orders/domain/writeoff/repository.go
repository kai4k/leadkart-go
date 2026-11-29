package writeoff

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists write-offs. Append-only: no update. Add writes the document, refreshes the
// order's receivable in the same transaction, and drains the events to the outbox.
type Repository interface {
	Add(ctx context.Context, w *WriteOff) error
	// ListByOrder returns an order's write-offs, oldest first.
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]*WriteOff, error)
}
