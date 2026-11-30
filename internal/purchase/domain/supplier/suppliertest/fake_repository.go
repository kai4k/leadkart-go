// Package suppliertest provides the in-memory FakeRepository implementing [supplier.Repository], used by
// app-layer handler tests. It is a faithful implementation of the contract, not a mock: the live GSTIN
// is unique per company, a missing or foreign-tenant supplier is ErrNotFound, and events are drained.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package suppliertest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// FakeRepository is the in-memory [supplier.Repository].
type FakeRepository struct {
	// Suppliers is the store by id.
	Suppliers map[supplier.ID]*supplier.Supplier
	// AddErr, when set, is returned by Add instead of the insert.
	AddErr error
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Suppliers: map[supplier.ID]*supplier.Supplier{}}
}

var _ supplier.Repository = (*FakeRepository)(nil)

// Add stores the supplier; supplier.ErrGSTINTaken when another live supplier of the company has its GSTIN.
func (r *FakeRepository) Add(_ context.Context, s *supplier.Supplier) error {
	if r.AddErr != nil {
		return r.AddErr
	}
	if g := s.Details().GSTIN; g != "" && s.IsActive() {
		for _, o := range r.Suppliers {
			if o.TenantID() == s.TenantID() && o.IsActive() && o.Details().GSTIN == g {
				return supplier.ErrGSTINTaken
			}
		}
	}
	_ = s.PullEvents()
	r.Suppliers[s.ID()] = s
	return nil
}

// GetByID returns the supplier of the tenant or supplier.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id supplier.ID) (*supplier.Supplier, error) {
	s, ok := r.Suppliers[id]
	if !ok || s.TenantID() != tenantID {
		return nil, supplier.ErrNotFound
	}
	return s, nil
}

// UpdateByID runs the mutator on the stored supplier and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id supplier.ID, mutator func(*supplier.Supplier) (bool, error)) error {
	s, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(s)
	if err != nil || !persist {
		return err
	}
	_ = s.PullEvents()
	return nil
}
