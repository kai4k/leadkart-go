// Package debitnotetest provides the in-memory FakeRepository implementing [debitnote.Repository]:
// a missing or foreign-tenant note is ErrNotFound and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package debitnotetest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// FakeRepository is the in-memory [debitnote.Repository].
type FakeRepository struct {
	// Notes is the store by id.
	Notes map[debitnote.ID]*debitnote.DebitNote
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Notes: map[debitnote.ID]*debitnote.DebitNote{}}
}

var _ debitnote.Repository = (*FakeRepository)(nil)

// Add stores the note.
func (r *FakeRepository) Add(_ context.Context, d *debitnote.DebitNote) error {
	_ = d.PullEvents()
	r.Notes[d.ID()] = d
	return nil
}

// GetByID returns the note of the tenant or debitnote.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id debitnote.ID) (*debitnote.DebitNote, error) {
	d, ok := r.Notes[id]
	if !ok || d.TenantID() != tenantID {
		return nil, debitnote.ErrNotFound
	}
	return d, nil
}

// ListLiveOfSupplier returns the supplier's notes that have neither failed nor been cancelled.
func (r *FakeRepository) ListLiveOfSupplier(_ context.Context, tenantID tenancy.ID, supplierID string) ([]*debitnote.DebitNote, error) {
	var out []*debitnote.DebitNote
	for _, d := range r.Notes {
		if d.TenantID() == tenantID && d.SupplierID() == supplierID && d.Status() != debitnote.StatusFailed && d.Status() != debitnote.StatusCancelled {
			out = append(out, d)
		}
	}
	return out, nil
}

// UpdateByID runs the mutator on the stored note and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id debitnote.ID, mutator func(*debitnote.DebitNote) (bool, error)) error {
	d, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(d)
	if err != nil || !persist {
		return err
	}
	_ = d.PullEvents()
	return nil
}
