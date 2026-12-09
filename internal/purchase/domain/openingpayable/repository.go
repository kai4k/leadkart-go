package openingpayable

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no opening payable for the (tenant, id) pair (404).
var ErrNotFound = errors.New("openingpayable: not found")

// Repository persists [OpeningPayable] entries. An entry is never deleted; its imported values are
// written once, and only its settlement moves ([OpeningPayable.ApplyPayment]).
type Repository interface {
	// AddMany posts the entries in one multi-row insert (ADR 0080: unnest, never COPY). Every entry
	// belongs to tenantID. It joins the transaction on ctx when there is one.
	AddMany(ctx context.Context, tenantID tenant.ID, ps []*OpeningPayable) error

	// GetByID returns the entry or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*OpeningPayable, error)

	// UpdateByID row-locks the entry, runs mutator and persists its settlement when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*OpeningPayable) (bool, error)) error
}
