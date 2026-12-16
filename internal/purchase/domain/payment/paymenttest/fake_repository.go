// Package paymenttest provides the in-memory FakeRepository implementing [payment.Repository]
// (append-only): a missing or foreign-tenant payment is ErrNotFound and events are drained on Add.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package paymenttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// FakeRepository is the in-memory [payment.Repository].
type FakeRepository struct {
	// Payments is the store by id.
	Payments map[payment.ID]*payment.Payment
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Payments: map[payment.ID]*payment.Payment{}}
}

var _ payment.Repository = (*FakeRepository)(nil)

// Add stores the payment; payment.ErrDuplicateReference when the tenant already holds a LIVE payment with its
// non-empty reference (the unique index of migration 20261216000001: a cancelled payment's reference does not count).
func (r *FakeRepository) Add(_ context.Context, p *payment.Payment) error {
	if p.Reference() != "" {
		for _, held := range r.Payments {
			if held.TenantID() == p.TenantID() && held.Reference() == p.Reference() && held.CancelledAt() == nil {
				return payment.ErrDuplicateReference
			}
		}
	}
	_ = p.PullEvents()
	r.Payments[p.ID()] = p
	return nil
}

// GetByID returns the payment of the tenant or payment.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id payment.ID) (*payment.Payment, error) {
	p, ok := r.Payments[id]
	if !ok || p.TenantID() != tenantID {
		return nil, payment.ErrNotFound
	}
	return p, nil
}

// UpdateByID runs the mutator on the stored payment and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id payment.ID, mutator func(*payment.Payment) (bool, error)) error {
	p, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(p)
	if err != nil || !persist {
		return err
	}
	_ = p.PullEvents()
	return nil
}
