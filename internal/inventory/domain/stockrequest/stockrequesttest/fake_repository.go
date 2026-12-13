// Package stockrequesttest is the in-memory [stockrequest.Repository].
package stockrequesttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// FakeRepository keeps decided requests by id. Single-test-owner: each test builds its own.
type FakeRepository struct {
	Requests map[stockrequest.ID]*stockrequest.Request
}

// NewFakeRepository returns an empty ledger.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Requests: map[stockrequest.ID]*stockrequest.Request{}}
}

var _ stockrequest.Repository = (*FakeRepository)(nil)

// Add records r, or answers [stockrequest.ErrAlreadyDecided].
func (f *FakeRepository) Add(_ context.Context, r *stockrequest.Request) error {
	if _, taken := f.Requests[r.ID()]; taken {
		return stockrequest.ErrAlreadyDecided
	}
	f.Requests[r.ID()] = r
	return nil
}

// GetByID returns the request of the tenant, or [stockrequest.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id stockrequest.ID) (*stockrequest.Request, error) {
	if r, ok := f.Requests[id]; ok && r.TenantID() == tenantID {
		return r, nil
	}
	return nil, stockrequest.ErrNotFound
}
