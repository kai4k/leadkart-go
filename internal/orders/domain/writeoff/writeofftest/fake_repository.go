// Package writeofftest provides an in-memory [writeoff.Repository] for handler tests.
package writeofftest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// FakeRepository stores write-offs in memory and keeps a running total per order, so a fake
// balance can subtract it.
type FakeRepository struct {
	Rows          []*writeoff.WriteOff
	DrainedEvents []writeoff.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

var _ writeoff.Repository = (*FakeRepository)(nil)

// Add appends w.
func (f *FakeRepository) Add(_ context.Context, w *writeoff.WriteOff) error {
	f.Rows = append(f.Rows, w)
	f.DrainedEvents = append(f.DrainedEvents, w.PullEvents()...)
	return nil
}

// ListByOrder returns the order's write-offs, oldest first.
func (f *FakeRepository) ListByOrder(_ context.Context, tid tenant.ID, orderID string) ([]*writeoff.WriteOff, error) {
	var out []*writeoff.WriteOff
	for _, w := range f.Rows {
		if w.TenantID() == tid && w.OrderID() == orderID {
			out = append(out, w)
		}
	}
	return out, nil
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
