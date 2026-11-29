// Package writeofftest provides an in-memory write-off ledger for handler tests. It satisfies
// command.WriteOffLedger and query.WriteOffLister (asserted where those packages' tests use it:
// this package cannot import them without a cycle).
package writeofftest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// FakeLedger stores write-offs in memory and keeps a running total per order, so a fake balance
// can subtract it.
type FakeLedger struct {
	Rows          []*writeoff.WriteOff
	DrainedEvents []writeoff.Event
}

// NewFakeLedger returns an empty ledger.
func NewFakeLedger() *FakeLedger { return &FakeLedger{} }

// Add appends w.
func (f *FakeLedger) Add(_ context.Context, w *writeoff.WriteOff) error {
	f.Rows = append(f.Rows, w)
	f.DrainedEvents = append(f.DrainedEvents, w.PullEvents()...)
	return nil
}

func (f *FakeLedger) ofOrder(tid tenant.ID, orderID string) []*writeoff.WriteOff {
	var out []*writeoff.WriteOff
	for _, w := range f.Rows {
		if w.TenantID() == tid && w.OrderID() == orderID {
			out = append(out, w)
		}
	}
	return out
}

// CountByOrder counts the order's write-offs.
func (f *FakeLedger) CountByOrder(_ context.Context, tid tenant.ID, orderID string) (int, error) {
	return len(f.ofOrder(tid, orderID)), nil
}

// ListByOrder returns the order's write-offs in the order they were added, after the cursor's row,
// at most limit.
func (f *FakeLedger) ListByOrder(_ context.Context, tid tenant.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error) {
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
func (f *FakeLedger) TotalFor(orderID string) int64 {
	var n int64
	for _, w := range f.Rows {
		if w.OrderID() == orderID {
			n += w.AmountPaise()
		}
	}
	return n
}
