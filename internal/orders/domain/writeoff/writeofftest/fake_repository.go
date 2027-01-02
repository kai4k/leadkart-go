// Package writeofftest provides an in-memory [writeoff.Repository] for handler tests.
package writeofftest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

// GetByID finds one write-off and says which row reversed it.
func (f *FakeRepository) GetByID(_ context.Context, tid tenancy.ID, id writeoff.ID) (*writeoff.WriteOff, error) {
	var found *writeoff.WriteOff
	var reversedBy writeoff.ID
	for _, w := range f.Rows {
		if w.TenantID() != tid {
			continue
		}
		if w.ID() == id {
			found = w
		}
		if w.ReversesID() == id {
			reversedBy = w.ID()
		}
	}
	if found == nil {
		return nil, writeoff.ErrNotFound
	}
	return writeoff.UnmarshalFromDB(writeoff.Snapshot{
		ID: found.ID(), TenantID: tid, OrderID: found.OrderID(), InvoiceID: found.InvoiceID(), NumberSeq: found.NumberSeq(),
		AmountPaise: found.AmountPaise(), Reason: found.Reason(), ApprovalRequestID: found.ApprovalRequestID(),
		IssuedBy: found.IssuedBy(), IssuedAt: found.IssuedAt(), ReversesID: found.ReversesID(), ReversedByID: reversedBy,
	}), nil
}

// Add appends w.
func (f *FakeRepository) Add(_ context.Context, w *writeoff.WriteOff) error {
	f.Rows = append(f.Rows, w)
	f.DrainedEvents = append(f.DrainedEvents, w.PullEvents()...)
	return nil
}

func (f *FakeRepository) ofOrder(tid tenancy.ID, orderID string) []*writeoff.WriteOff {
	var out []*writeoff.WriteOff
	for _, w := range f.Rows {
		if w.TenantID() == tid && w.OrderID() == orderID {
			out = append(out, w)
		}
	}
	return out
}

// CountByOrder counts the order's write-offs.
func (f *FakeRepository) CountByOrder(_ context.Context, tid tenancy.ID, orderID string) (int, error) {
	return len(f.ofOrder(tid, orderID)), nil
}

// ListByOrder returns the order's write-offs in the order they were added, after the cursor's row,
// at most limit.
func (f *FakeRepository) ListByOrder(_ context.Context, tid tenancy.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error) {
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

// TotalFor sums an order's write-offs, less their reversals.
func (f *FakeRepository) TotalFor(orderID string) int64 {
	var n int64
	for _, w := range f.Rows {
		switch {
		case w.OrderID() != orderID:
		case w.ReversesID() != "":
			n -= w.AmountPaise()
		default:
			n += w.AmountPaise()
		}
	}
	return n
}
