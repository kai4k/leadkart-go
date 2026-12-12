package dispatchrequest

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound is returned by [Repository.GetByID] and [Repository.UpdateByID] when the attempt has no row.
var ErrNotFound = errors.New("dispatchrequest: not found")

// ErrAlreadyExists is returned by [Repository.Add] when the attempt is already in the ledger.
var ErrAlreadyExists = errors.New("dispatchrequest: already exists")

// Repository persists [Request] rows. Every method joins the transaction on ctx when there is one.
type Repository interface {
	// Add inserts a new request; a second Add of the attempt is [ErrAlreadyExists].
	Add(ctx context.Context, r *Request) error
	// GetByID returns the request or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Request, error)
	// UpdateByID runs mutator on the row-locked request: (true, nil) persists, (false, nil) is a no-op.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Request) (bool, error)) error
}
