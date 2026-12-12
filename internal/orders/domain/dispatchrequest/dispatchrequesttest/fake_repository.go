// Package dispatchrequesttest provides the in-memory [dispatchrequest.Repository].
package dispatchrequesttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
)

// FakeRepository is the in-memory ledger. It stores and returns copies, as a database does, so a
// mutation that fails or reports no change is never visible. Use [NewFakeRepository].
type FakeRepository struct {
	Store map[dispatchrequest.ID]*dispatchrequest.Request
}

var _ dispatchrequest.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty ledger.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[dispatchrequest.ID]*dispatchrequest.Request{}}
}

func clone(r *dispatchrequest.Request) *dispatchrequest.Request {
	return dispatchrequest.UnmarshalFromDB(dispatchrequest.Snapshot{
		ID: r.ID(), TenantID: r.TenantID(), OrderID: r.OrderID(), ConsignmentNoteID: r.ConsignmentNoteID(),
		Status: r.Status(), Reason: r.Reason(), Items: r.Items(), RequestedBy: r.RequestedBy(),
		DecidedAt: r.DecidedAt(), UpdatedAt: r.UpdatedAt(),
	})
}

// Add satisfies [dispatchrequest.Repository].
func (r *FakeRepository) Add(_ context.Context, req *dispatchrequest.Request) error {
	if _, ok := r.Store[req.ID()]; ok {
		return dispatchrequest.ErrAlreadyExists
	}
	r.Store[req.ID()] = clone(req)
	return nil
}

// GetByID satisfies [dispatchrequest.Repository].
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id dispatchrequest.ID) (*dispatchrequest.Request, error) {
	req, ok := r.Store[id]
	if !ok || req.TenantID() != tenantID {
		return nil, dispatchrequest.ErrNotFound
	}
	return clone(req), nil
}

// UpdateByID satisfies [dispatchrequest.Repository]: the mutated copy is stored only when the mutator
// reports a change and no error.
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
