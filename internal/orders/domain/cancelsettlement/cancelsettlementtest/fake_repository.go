// Package cancelsettlementtest provides the in-memory FakeRepository implementing [cancelsettlement.Repository]: one
// settlement per (tenant, order), a second is cancelsettlement.ErrAlreadyRecorded. One fake per test: it carries no lock.
package cancelsettlementtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
)

type key struct {
	tenant tenant.ID
	order  cancelsettlement.ID
}

// FakeRepository is the in-memory [cancelsettlement.Repository].
type FakeRepository struct {
	settlements map[key]*cancelsettlement.Settlement
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{settlements: map[key]*cancelsettlement.Settlement{}}
}

var _ cancelsettlement.Repository = (*FakeRepository)(nil)

// Add stores the settlement; a second one for an order is cancelsettlement.ErrAlreadyRecorded.
func (r *FakeRepository) Add(_ context.Context, s *cancelsettlement.Settlement) error {
	k := key{s.TenantID(), s.OrderID()}
	if _, taken := r.settlements[k]; taken {
		return cancelsettlement.ErrAlreadyRecorded
	}
	r.settlements[k] = s
	return nil
}

// GetByID returns the order's settlement, or cancelsettlement.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, orderID cancelsettlement.ID) (*cancelsettlement.Settlement, error) {
	s, ok := r.settlements[key{tenantID, orderID}]
	if !ok {
		return nil, cancelsettlement.ErrNotFound
	}
	return s, nil
}

// Len is the number of settlements stored.
func (r *FakeRepository) Len() int { return len(r.settlements) }
