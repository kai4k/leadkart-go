package material

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no material for the (tenant, id) pair (404).
var ErrNotFound = errors.New("material: not found")

// ErrMaterialLockNotHeld — a stock movement written without the company's packing-material lock: a programming
// error of the writer, refused so the transaction rolls back.
var ErrMaterialLockNotHeld = errors.New("material: stock moved without the company's packing-material lock")

// ErrNameTaken — the company already has a material with this name (409).
var ErrNameTaken = errors.New("material: a material with this name already exists")

// Repository persists [Material] aggregates and their append-only ledger.
type Repository interface {
	// Add persists a new material and drains its events. [ErrNameTaken] on the unique name key.
	Add(ctx context.Context, m *Material) error

	// GetByID returns the material or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Material, error)

	// UpdateByID row-locks the material, runs mutator, persists the row, the queued ledger rows and
	// the events when it returns (true, nil); (false, nil) is a no-op; an error rolls back. Joins a
	// surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Material) (bool, error)) error
}
