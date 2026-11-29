// Package materialtest provides the in-memory FakeRepository implementing [material.Repository]: the
// name is unique per company, a missing or foreign-tenant material is ErrNotFound, and the queued ledger
// rows and events are drained on every persisted change (the ledger is kept, in order, in Ledger).
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package materialtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// FakeRepository is the in-memory [material.Repository].
type FakeRepository struct {
	// Materials is the store by id.
	Materials map[material.ID]*material.Material
	// Ledger is every ledger row written, by material, oldest first.
	Ledger map[material.ID][]material.Movement
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Materials: map[material.ID]*material.Material{}, Ledger: map[material.ID][]material.Movement{}}
}

var _ material.Repository = (*FakeRepository)(nil)

// Add stores the material; material.ErrNameTaken when the company already has the name.
func (r *FakeRepository) Add(_ context.Context, m *material.Material) error {
	for _, o := range r.Materials {
		if o.TenantID() == m.TenantID() && o.NameKey() == m.NameKey() {
			return material.ErrNameTaken
		}
	}
	_ = m.PullEvents()
	r.Materials[m.ID()] = m
	return nil
}

// GetByID returns the material of the tenant or material.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id material.ID) (*material.Material, error) {
	m, ok := r.Materials[id]
	if !ok || m.TenantID() != tenantID {
		return nil, material.ErrNotFound
	}
	return m, nil
}

// UpdateByID runs the mutator on the stored material and writes its queued ledger rows and events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id material.ID, mutator func(*material.Material) (bool, error)) error {
	m, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(m)
	if err != nil || !persist {
		_ = m.PullMovements()
		return err
	}
	r.Ledger[id] = append(r.Ledger[id], m.PullMovements()...)
	_ = m.PullEvents()
	return nil
}
