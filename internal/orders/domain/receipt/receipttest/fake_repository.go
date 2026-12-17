// Package receipttest provides the in-memory FakeRepository implementing [receipt.Repository]: a missing or
// foreign-tenant receipt is ErrNotFound, a non-empty reference is unique among a company's live receipts (a cancelled one frees it; a transfer's is exempt),
// and the events drained on Add and UpdateByID are kept in Events. One fake per test: it carries no lock, so it
// must not be shared across parallel tests.
package receipttest

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// FakeRepository is the in-memory [receipt.Repository].
type FakeRepository struct {
	// Receipts is the store by id.
	Receipts map[receipt.ID]*receipt.Receipt
	// Events is every event drained, in order.
	Events []receipt.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Receipts: map[receipt.ID]*receipt.Receipt{}}
}

var _ receipt.Repository = (*FakeRepository)(nil)

// Add stores the receipt and drains its events; a duplicate reference is receipt.ErrDuplicateReference.
func (r *FakeRepository) Add(_ context.Context, rc *receipt.Receipt) error {
	if _, taken := r.Receipts[rc.ID()]; taken {
		return fmt.Errorf("receipttest: duplicate id %s", rc.ID())
	}
	if ref := rc.Reference(); ref != "" && rc.Method() != payment.MethodOrderTransfer {
		for _, e := range r.Receipts {
			if e.TenantID() == rc.TenantID() && e.Reference() == ref && !e.IsCancelled() && e.Method() != payment.MethodOrderTransfer {
				return receipt.ErrDuplicateReference
			}
		}
	}
	r.Receipts[rc.ID()] = rc
	r.Events = append(r.Events, rc.PullEvents()...)
	return nil
}

// GetByID returns the tenant's receipt or receipt.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id receipt.ID) (*receipt.Receipt, error) {
	rc, ok := r.Receipts[id]
	if !ok || rc.TenantID() != tenantID {
		return nil, receipt.ErrNotFound
	}
	return rc, nil
}

// GetByIDs returns the tenant's receipts named that are there, in id order.
func (r *FakeRepository) GetByIDs(_ context.Context, tenantID tenant.ID, ids []receipt.ID) ([]*receipt.Receipt, error) {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	out := make([]*receipt.Receipt, 0, len(sorted))
	for _, id := range slices.Compact(sorted) {
		if rc, ok := r.Receipts[id]; ok && rc.TenantID() == tenantID {
			out = append(out, rc)
		}
	}
	return out, nil
}

// UpdateByID runs the mutator on the stored receipt and drains its events when it persists.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id receipt.ID, mutator func(*receipt.Receipt) (bool, error)) error {
	rc, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := mutator(rc)
	if err != nil || !persist {
		return err
	}
	r.Events = append(r.Events, rc.PullEvents()...)
	return nil
}

// ListEarmarkedByOrder returns the ids of the order's pending or held, not cancelled receipts, in id order.
func (r *FakeRepository) ListEarmarkedByOrder(_ context.Context, tenantID tenant.ID, orderID string) ([]receipt.ID, error) {
	out := []receipt.ID{}
	for _, rc := range r.Receipts {
		if rc.TenantID() == tenantID && rc.OrderID() == orderID && !rc.IsCancelled() &&
			(rc.Earmark() == receipt.EarmarkPending || rc.Earmark() == receipt.EarmarkHeld) {
			out = append(out, rc.ID())
		}
	}
	slices.Sort(out)
	return out, nil
}

// GetHeldPaiseOfOrder is the sum of the amounts of the order's held, not cancelled receipts.
func (r *FakeRepository) GetHeldPaiseOfOrder(_ context.Context, tenantID tenant.ID, orderID string) (int64, error) {
	var sum int64
	for _, rc := range r.Receipts {
		if rc.TenantID() == tenantID && rc.OrderID() == orderID && !rc.IsCancelled() && rc.Earmark() == receipt.EarmarkHeld {
			sum += rc.AmountPaise()
		}
	}
	return sum, nil
}
