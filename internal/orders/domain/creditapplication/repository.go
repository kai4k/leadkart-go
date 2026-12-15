package creditapplication

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no application for the (tenant, id) pair, or (from [CheckLines]) a named target that is not there (404).
var ErrNotFound = errors.New("creditapplication: not found")

// Repository persists credit applications. An entry is written once and never changed or deleted: an
// application is undone by adding its reversal.
//
// arch-test:append-only table=orders.credit_applications — an entry is written once; a reversal is a new entry (ADR 0071).
type Repository interface {
	// Add writes the batch's entries and drains its events. A second reversal of one application (the
	// (tenant_id, reverses_id) unique key) is [ErrAlreadyReversed] and writes nothing. Joins a surrounding
	// transaction.
	Add(ctx context.Context, b *Batch) error

	// GetByID returns the entry with its ReversedByID (the reversal's id, or ""), or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Application, error)

	// ListLiveBySource returns the source's applications that stand: neither a reversal nor reversed.
	ListLiveBySource(ctx context.Context, tenantID tenant.ID, sourceID string) ([]*Application, error)
}
