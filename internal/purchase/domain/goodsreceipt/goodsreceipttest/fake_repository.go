// Package goodsreceipttest provides the in-memory FakeRepository implementing [goodsreceipt.Repository]:
// a missing or foreign-tenant receipt is ErrNotFound and events are drained on every persisted change.
// One fake per test: it carries no lock, so it must not be shared across parallel tests.
package goodsreceipttest

import (
	"cmp"
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
func (r *FakeRepository) Add(ctx context.Context, g *goodsreceipt.GoodsReceipt) error {
	if r.AddErr != nil {
		return r.AddErr
	}
	// the unique key of purchase.goods_receipt_keys
	if seq, found, _ := r.GetBooking(ctx, g.TenantID(), g.SupplierID(), goodsreceipt.RefKey(g.SupplierRef()), g.LineKeys()); found {
		return &goodsreceipt.DuplicateError{NumberSeq: seq}
	}
	_ = g.PullEvents()
	r.Receipts[g.ID()] = g
	return nil
}

// GetByID returns the receipt of the tenant or goodsreceipt.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id goodsreceipt.ID) (*goodsreceipt.GoodsReceipt, error) {
	g, ok := r.Receipts[id]
	if !ok || g.TenantID() != tenantID {
		return nil, goodsreceipt.ErrNotFound
	}
	return g, nil
}

// GetByIDs returns the tenant's receipts among ids.
func (r *FakeRepository) GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []goodsreceipt.ID) ([]*goodsreceipt.GoodsReceipt, error) {
	var out []*goodsreceipt.GoodsReceipt
	for _, id := range ids {
		if g, err := r.GetByID(ctx, tenantID, id); err == nil {
			out = append(out, g)
		}
	}
	return out, nil
}

// GetBooking answers the stored, neither failed nor cancelled, receipt of the supplier whose challan key and a line key match.
func (r *FakeRepository) GetBooking(_ context.Context, tenantID tenancy.ID, supplierID, refKey string, lineKeys []string) (int64, bool, error) {
	// a failed or cancelled receipt has released its keys (released_at in purchase.goods_receipt_keys)
	for _, g := range r.Receipts {
		if g.TenantID() != tenantID || g.SupplierID() != supplierID || goodsreceipt.RefKey(g.SupplierRef()) != refKey || g.Status() == goodsreceipt.StatusFailed || g.Status() == goodsreceipt.StatusCancelled {
			continue
		}
		for _, k := range g.LineKeys() {
			if slices.Contains(lineKeys, k) {
				return g.NumberSeq(), true, nil
			}
		}
	}
	return 0, false, nil
}

// GetLatestWithBatch returns the supplier's latest stored receipt carrying the batch.
func (r *FakeRepository) GetLatestWithBatch(_ context.Context, tenantID tenancy.ID, supplierID, batchID string, sources ...string) (*goodsreceipt.GoodsReceipt, error) {
	var out, other *goodsreceipt.GoodsReceipt
	for _, g := range r.Receipts {
		if g.TenantID() != tenantID || g.SupplierID() != supplierID {
			continue
		}
		for _, l := range g.Lines() {
			if l.BatchID == batchID && (out == nil || g.NumberSeq() > out.NumberSeq()) {
				out = g
			}
			if slices.Contains(sources, l.BatchID) && (other == nil || g.NumberSeq() > other.NumberSeq()) {
				other = g
			}
		}
	}
	out = cmp.Or(out, other)
	if out == nil {
		return nil, goodsreceipt.ErrNotFound
	}
	return out, nil
}

// UpdateByID runs the mutator on the stored receipt and drains its events.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id goodsreceipt.ID, mutator func(*goodsreceipt.GoodsReceipt) (bool, error)) error {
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
