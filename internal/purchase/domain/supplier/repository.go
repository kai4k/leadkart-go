package supplier

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no supplier for the (tenant, id) pair (404).
var ErrNotFound = errors.New("supplier: not found")

// ErrGSTINTaken — the company already has a live supplier with this GSTIN (409).
var ErrGSTINTaken = errors.New("supplier: a live supplier already has this GSTIN")

// Repository persists [Supplier] aggregates.
type Repository interface {
	// Add persists a new supplier and drains its events. [ErrGSTINTaken] on the live-GSTIN unique index.
	Add(ctx context.Context, s *Supplier) error

	// AddMany persists the suppliers of one workbook import chunk (all of tenantID, from [NewImported]:
	// no events) in ONE multi-row statement, joining the ambient transaction (the chunk's) when ctx
	// carries one. [ErrGSTINTaken] when one would be a second live supplier of its GSTIN.
	AddMany(ctx context.Context, tenantID tenant.ID, ss []*Supplier) error

	// ListLiveGSTINs answers, among gstins, those a live (active) supplier of tenantID holds, each with
	// that supplier's id.
	ListLiveGSTINs(ctx context.Context, tenantID tenant.ID, gstins []string) (map[string]ID, error)

	// GetByID returns the supplier or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Supplier, error)

	// UpdateByID row-locks the supplier, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Supplier) (bool, error)) error
}
