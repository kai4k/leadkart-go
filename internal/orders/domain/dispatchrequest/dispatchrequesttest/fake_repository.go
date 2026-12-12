// Package dispatchrequesttest provides the in-memory [dispatchrequest.Repository].
package dispatchrequesttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
)

// FakeRepository is the in-memory ledger. Use [NewFakeRepository].
type FakeRepository struct {
	Store map[dispatchrequest.ID]*dispatchrequest.Request
}

var _ dispatchrequest.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty ledger.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[dispatchrequest.ID]*dispatchrequest.Request{}}
}

// Add satisfies [dispatchrequest.Repository].
func (r *FakeRepository) Add(_ context.Context, req *dispatchrequest.Request) error {
	if _, ok := r.Store[req.ID()]; ok {
		return dispatchrequest.ErrAlreadyExists
	}
	r.Store[req.ID()] = req
	return nil
}

// GetByID satisfies [dispatchrequest.Repository].
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id dispatchrequest.ID) (*dispatchrequest.Request, error) {
	req, ok := r.Store[id]
	if !ok || req.TenantID() != tenantID {
		return nil, dispatchrequest.ErrNotFound
	}
	return req, nil
}

// UpdateByID satisfies [dispatchrequest.Repository]: the request is stored again only when the mutator reports a change.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id dispatchrequest.ID, mutator func(*dispatchrequest.Request) (bool, error)) error {
	req, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	changed, mErr := mutator(req)
	if mErr != nil {
		return mErr
	}
	if changed {
		r.Store[id] = req
	}
	return nil
}
