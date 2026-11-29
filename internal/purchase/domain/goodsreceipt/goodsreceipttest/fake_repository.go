// Package goodsreceipttest provides the in-memory FakeRepository implementing [goodsreceipt.Repository]:
// a missing or foreign-tenant receipt is ErrNotFound and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package goodsreceipttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// FakeRepository is the in-memory [goodsreceipt.Repository].
type FakeRepository struct {
	// Receipts is the store by id.
	Receipts map[goodsreceipt.ID]*goodsreceipt.GoodsReceipt
	// AddErr, when set, is returned by Add instead of the insert (drives "the receipt row fails" tests).
	AddErr error
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Receipts: map[goodsreceipt.ID]*goodsreceipt.GoodsReceipt{}}
}

var _ goodsreceipt.Repository = (*FakeRepository)(nil)

// Add stores the receipt.
func (r *FakeRepository) Add(_ context.Context, g *goodsreceipt.GoodsReceipt) error {
	if r.AddErr != nil {
		return r.AddErr
	}
	_ = g.PullEvents()
	r.Receipts[g.ID()] = g
	return nil
}

// GetByID returns the receipt of the tenant or goodsreceipt.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id goodsreceipt.ID) (*goodsreceipt.GoodsReceipt, error) {
	g, ok := r.Receipts[id]
	if !ok || g.TenantID() != tenantID {
		return nil, goodsreceipt.ErrNotFound
	}
	return g, nil
}

// UpdateByID runs the mutator on the stored receipt and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id goodsreceipt.ID, mutator func(*goodsreceipt.GoodsReceipt) (bool, error)) error {
	g, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(g)
	if err != nil || !persist {
		return err
	}
	_ = g.PullEvents()
	return nil
}
