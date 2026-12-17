package cheque

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists [Cheque] aggregates. It owns the transaction of UpdateByID unless the
// caller's unit of work is already open on ctx, and it keeps the receivables of the orders the
// cheque is allocated to in step with its state (in_cheques_paise).
type Repository interface {
	// Add stores a new cheque with its allocations; [ErrDuplicate] when an active cheque of the
	// same bank already carries the number.
	Add(ctx context.Context, c *Cheque) error
	// GetByID returns the cheque or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Cheque, error)
	// ListByIDs returns the named cheques, unlocked, in id order, in one read; an id that names no cheque is absent.
	ListByIDs(ctx context.Context, tenantID tenant.ID, ids []ID) ([]*Cheque, error)
	// UpdateByID loads the cheque under a row lock, runs fn, and persists when fn answers
	// (true, nil); (false, nil) writes nothing; an error rolls back.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Cheque) (bool, error)) error
}
