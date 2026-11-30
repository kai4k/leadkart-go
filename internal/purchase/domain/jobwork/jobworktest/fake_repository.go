// Package jobworktest provides the in-memory FakeRepository implementing [jobwork.Repository]: a missing
// or foreign-tenant challan is ErrNotFound and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package jobworktest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

// FakeRepository is the in-memory [jobwork.Repository].
type FakeRepository struct {
	// Challans is the store by id.
	Challans map[jobwork.ID]*jobwork.Challan
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Challans: map[jobwork.ID]*jobwork.Challan{}}
}

var _ jobwork.Repository = (*FakeRepository)(nil)

// Add stores the challan.
func (r *FakeRepository) Add(_ context.Context, c *jobwork.Challan) error {
	_ = c.PullEvents()
	r.Challans[c.ID()] = c
	return nil
}

// GetByID returns the challan of the tenant or jobwork.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id jobwork.ID) (*jobwork.Challan, error) {
	c, ok := r.Challans[id]
	if !ok || c.TenantID() != tenantID {
		return nil, jobwork.ErrNotFound
	}
	return c, nil
}

// UpdateByID runs the mutator on the stored challan and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id jobwork.ID, mutator func(*jobwork.Challan) (bool, error)) error {
	c, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(c)
	if err != nil || !persist {
		return err
	}
	_ = c.PullEvents()
	return nil
}
