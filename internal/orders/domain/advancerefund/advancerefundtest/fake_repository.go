// Package advancerefundtest provides the in-memory FakeRepository implementing [advancerefund.Repository]
// (append-only): a second reversal of one refund is ErrAlreadyReversed and writes nothing, ReversedByID is worked
// out on read, and the events drained on Add are kept in Events. One fake per test: it carries no lock, so it
// must not be shared across parallel tests.
package advancerefundtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// FakeRepository is the in-memory [advancerefund.Repository].
type FakeRepository struct {
	// Rows is the store by id, as written.
	Rows map[advancerefund.ID]*advancerefund.Refund
	// Events is every event drained on Add, in order.
	Events []advancerefund.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Rows: map[advancerefund.ID]*advancerefund.Refund{}}
}

var _ advancerefund.Repository = (*FakeRepository)(nil)

// Add stores the row; a reversal of a refund another row already reverses (the unique key on
// (tenant_id, reverses_id)) is advancerefund.ErrAlreadyReversed.
func (r *FakeRepository) Add(_ context.Context, a *advancerefund.Refund) error {
	if _, taken := r.Rows[a.ID()]; taken {
		return fmt.Errorf("advancerefundtest: duplicate id %s", a.ID())
	}
	if a.ReversesID() != "" {
		if by := r.reversalOf(a.TenantID(), a.ReversesID()); by != "" {
			return fmt.Errorf("%w: %s by %s", advancerefund.ErrAlreadyReversed, a.ReversesID(), by)
		}
	}
	r.Rows[a.ID()] = a
	r.Events = append(r.Events, a.PullEvents()...)
	return nil
}

// GetByID returns the tenant's row with its ReversedByID, or advancerefund.ErrNotFound.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id advancerefund.ID) (*advancerefund.Refund, error) {
	a, ok := r.Rows[id]
	if !ok || a.TenantID() != tenantID {
		return nil, advancerefund.ErrNotFound
	}
	return r.read(a), nil
}

// ListByReceipt returns the receipt's rows, oldest first.
func (r *FakeRepository) ListByReceipt(_ context.Context, tenantID tenant.ID, receiptID receipt.ID) ([]*advancerefund.Refund, error) {
	return r.list(func(a *advancerefund.Refund) bool { return a.TenantID() == tenantID && a.ReceiptID() == receiptID }), nil
}

// ListByOrder returns the rows of the order's choice, oldest first.
func (r *FakeRepository) ListByOrder(_ context.Context, tenantID tenant.ID, orderID string) ([]*advancerefund.Refund, error) {
	return r.list(func(a *advancerefund.Refund) bool { return a.TenantID() == tenantID && a.OrderID() == orderID }), nil
}

func (r *FakeRepository) list(keep func(*advancerefund.Refund) bool) []*advancerefund.Refund {
	out := []*advancerefund.Refund{}
	for _, a := range r.Rows {
		if keep(a) {
			out = append(out, r.read(a))
		}
	}
	slices.SortFunc(out, func(x, y *advancerefund.Refund) int {
		return cmp.Or(x.CreatedAt().Compare(y.CreatedAt()), cmp.Compare(x.ID(), y.ID()))
	})
	return out
}

// reversalOf is the id of the row reversing id, or "".
func (r *FakeRepository) reversalOf(tenantID tenant.ID, id advancerefund.ID) advancerefund.ID {
	for _, a := range r.Rows {
		if a.TenantID() == tenantID && a.ReversesID() == id {
			return a.ID()
		}
	}
	return ""
}

// read rehydrates a stored row with its ReversedByID, as the adapter's read does.
func (r *FakeRepository) read(a *advancerefund.Refund) *advancerefund.Refund {
	return advancerefund.UnmarshalFromDB(advancerefund.Snapshot{ID: a.ID(), TenantID: a.TenantID(), NumberSeq: a.NumberSeq(),
		CustomerLeadID: a.CustomerLeadID(), ReceiptID: a.ReceiptID(), OrderID: a.OrderID(), AmountPaise: a.AmountPaise(), Method: a.Method(),
		Reference: a.Reference(), Notes: a.Notes(), PaidOn: a.PaidOn(), ReversesID: a.ReversesID(), Reason: a.Reason(), CreatedAt: a.CreatedAt(),
		Author: a.Author(), ReversedByID: r.reversalOf(a.TenantID(), a.ID())})
}
