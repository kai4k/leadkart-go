// Package writeofftest provides an in-memory [writeoff.Repository] for handler tests.
package writeofftest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// FakeRepository stores write-offs in memory and keeps a running total per order, so a fake
// balance can subtract it.
type FakeRepository struct {
	Rows          []*writeoff.WriteOff
	DrainedEvents []writeoff.Event
}

var _ writeoff.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

// Add appends w.
func (f *FakeRepository) Add(_ context.Context, w *writeoff.WriteOff) error {
	f.Rows = append(f.Rows, w)
	f.DrainedEvents = append(f.DrainedEvents, w.PullEvents()...)
	return nil
}

func (f *FakeRepository) ofOrder(tid tenant.ID, orderID string) []*writeoff.WriteOff {
	var out []*writeoff.WriteOff
	for _, w := range f.Rows {
		if w.TenantID() == tid && w.OrderID() == orderID {
			out = append(out, w)
		}
	}
	return out
}

// CountByOrder counts the order's write-offs.
func (f *FakeRepository) CountByOrder(_ context.Context, tid tenant.ID, orderID string) (int, error) {
	return len(f.ofOrder(tid, orderID)), nil
}

// ListByOrder returns the order's write-offs in the order they were added, after the cursor's row,
// at most limit.
func (f *FakeRepository) ListByOrder(_ context.Context, tid tenant.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error) {
	rows := f.ofOrder(tid, orderID)
	if after.ID != "" {
		for i, w := range rows {
			if w.ID().String() == after.ID {
				rows = rows[i+1:]
				break
			}
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// TotalFor sums an order's write-offs.
func (f *FakeRepository) TotalFor(orderID string) int64 {
	var n int64
	for _, w := range f.Rows {
		if w.OrderID() == orderID {
			n += w.AmountPaise()
		}
	}
	return n
}
