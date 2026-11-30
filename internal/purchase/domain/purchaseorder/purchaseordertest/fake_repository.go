// Package purchaseordertest provides the in-memory FakeRepository implementing [purchaseorder.Repository]:
// a missing or foreign-tenant order is ErrNotFound and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package purchaseordertest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// FakeRepository is the in-memory [purchaseorder.Repository].
type FakeRepository struct {
	// Orders is the store by id.
	Orders map[purchaseorder.ID]*purchaseorder.PurchaseOrder
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Orders: map[purchaseorder.ID]*purchaseorder.PurchaseOrder{}}
}

var _ purchaseorder.Repository = (*FakeRepository)(nil)

// Add stores the order.
func (r *FakeRepository) Add(_ context.Context, po *purchaseorder.PurchaseOrder) error {
	_ = po.PullEvents()
	r.Orders[po.ID()] = po
	return nil
}

// GetByID returns the order of the tenant or purchaseorder.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id purchaseorder.ID) (*purchaseorder.PurchaseOrder, error) {
	po, ok := r.Orders[id]
	if !ok || po.TenantID() != tenantID {
		return nil, purchaseorder.ErrNotFound
	}
	return po, nil
}

// UpdateByID runs the mutator on the stored order and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id purchaseorder.ID, mutator func(*purchaseorder.PurchaseOrder) (bool, error)) error {
	po, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(po)
	if err != nil || !persist {
		return err
	}
	_ = po.PullEvents()
	return nil
}
