// Package suppliertest provides the in-memory FakeRepository implementing [supplier.Repository], used by
// app-layer handler tests. It is a faithful implementation of the contract, not a mock: the live GSTIN
// is unique per company, a missing or foreign-tenant supplier is ErrNotFound, and events are drained.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package suppliertest

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// FakeRepository is the in-memory [supplier.Repository].
type FakeRepository struct {
	// Suppliers is the store by id.
	Suppliers map[supplier.ID]*supplier.Supplier
	// AddErr, when set, is returned by Add and AddMany instead of the insert.
	AddErr error
	// AddManyCalls counts the chunks AddMany stored.
	AddManyCalls int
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

// AddMany stores the chunk's suppliers, all or none, as the one statement does: a supplier of another
// tenant is refused, supplier.ErrGSTINTaken when one would be a second live supplier of its GSTIN
// (the store's, or an earlier one of the chunk) and supplier.ErrSourceKeyTaken when a key is taken.
func (r *FakeRepository) AddMany(_ context.Context, tenantID tenant.ID, ss []*supplier.Supplier) error {
	if r.AddErr != nil {
		return r.AddErr
	}
	live, keys := map[string]bool{}, map[string]bool{}
	for _, o := range r.Suppliers {
		if o.TenantID() == tenantID && o.Origin() != nil {
			keys[o.Origin().SourceKey] = true
		}
		if o.TenantID() == tenantID && o.IsActive() && o.Details().GSTIN != "" {
			live[o.Details().GSTIN] = true
		}
	}
	for _, s := range ss {
		if s.TenantID() != tenantID {
			return fmt.Errorf("suppliertest: AddMany: a supplier of %s in the chunk of %s", s.TenantID(), tenantID)
		}
		if g := s.Details().GSTIN; g != "" && s.IsActive() {
			if live[g] {
				return supplier.ErrGSTINTaken
			}
			live[g] = true
		}
		if o := s.Origin(); o != nil {
			if keys[o.SourceKey] {
				return supplier.ErrSourceKeyTaken
			}
			keys[o.SourceKey] = true
		}
	}
	for _, s := range ss {
		_ = s.PullEvents()
		r.Suppliers[s.ID()] = s
	}
	r.AddManyCalls++
	return nil
}

// ListIDsBySourceKeys answers the keys among keys that a supplier of the tenant carries, with its id.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenant.ID, keys []string) (map[string]supplier.ID, error) {
	out := map[string]supplier.ID{}
	for _, o := range r.Suppliers {
		if og := o.Origin(); og != nil && o.TenantID() == tenantID && slices.Contains(keys, og.SourceKey) {
			out[og.SourceKey] = o.ID()
		}
	}
	return out, nil
}

// ListLiveGSTINs answers the GSTINs among gstins a live supplier of the tenant holds, with its id.
func (r *FakeRepository) ListLiveGSTINs(_ context.Context, tenantID tenant.ID, gstins []string) (map[string]supplier.ID, error) {
	out := map[string]supplier.ID{}
	for _, o := range r.Suppliers {
		if g := o.Details().GSTIN; o.TenantID() == tenantID && o.IsActive() && slices.Contains(gstins, g) {
			out[g] = o.ID()
		}
	}
	return out, nil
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
