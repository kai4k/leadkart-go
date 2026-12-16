// Package consignmentnotetest provides the in-memory FakeRepository
// implementing [consignmentnote.Repository]. TDL canon.
package consignmentnotetest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is an in-memory [consignmentnote.Repository].
type FakeRepository struct {
	Store         map[consignmentnote.ID]*consignmentnote.ConsignmentNote
	ByOrderID     map[consignmentnote.OrderID]consignmentnote.ID
	DrainedEvents []consignmentnote.Event
}

// NewFakeRepository constructs an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		Store:     make(map[consignmentnote.ID]*consignmentnote.ConsignmentNote),
		ByOrderID: make(map[consignmentnote.OrderID]consignmentnote.ID),
	}
}

// Compile-time interface conformance.
var _ consignmentnote.Repository = (*FakeRepository)(nil)

// Add satisfies [consignmentnote.Repository]. Enforces the partial-
// unique invariant.
func (r *FakeRepository) Add(_ context.Context, cn *consignmentnote.ConsignmentNote) error {
	if _, ok := r.ByOrderID[cn.OrderID()]; ok {
		return consignmentnote.ErrAlreadyExistsForOrder
	}
	r.Store[cn.ID()] = cn
	r.ByOrderID[cn.OrderID()] = cn.ID()
	r.DrainedEvents = append(r.DrainedEvents, cn.PullEvents()...)
	return nil
}

// GetByID satisfies [consignmentnote.Repository].
func (r *FakeRepository) GetByID(
	_ context.Context, tenantID tenant.ID, id consignmentnote.ID,
) (*consignmentnote.ConsignmentNote, error) {
	cn, ok := r.Store[id]
	if !ok || cn.TenantID() != tenantID {
		return nil, consignmentnote.ErrNotFound
	}
	return cn, nil
}

// GetByOrderID satisfies [consignmentnote.Repository].
func (r *FakeRepository) GetByOrderID(
	_ context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID,
) (*consignmentnote.ConsignmentNote, error) {
	id, ok := r.ByOrderID[orderID]
	if !ok {
		return nil, consignmentnote.ErrNotFound
	}
	cn := r.Store[id]
	if cn.TenantID() != tenantID {
		return nil, consignmentnote.ErrNotFound
	}
	return cn, nil
}

// UpdateByID satisfies [consignmentnote.Repository].
func (r *FakeRepository) UpdateByID(
	ctx context.Context, tenantID tenant.ID, id consignmentnote.ID,
	mutator func(*consignmentnote.ConsignmentNote) (bool, error),
) error {
	cn, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	changed, mErr := mutator(cn)
	if mErr != nil {
		return mErr
	}
	if !changed {
		return nil
	}
	r.DrainedEvents = append(r.DrainedEvents, cn.PullEvents()...)
	return nil
}

// FakeReopenRepository is an in-memory [consignmentnote.ReopenRepository]: the latest reopen per order.
type FakeReopenRepository struct {
	At map[consignmentnote.OrderID]time.Time
}

// NewFakeReopenRepository constructs an empty fake.
func NewFakeReopenRepository() *FakeReopenRepository {
	return &FakeReopenRepository{At: make(map[consignmentnote.OrderID]time.Time)}
}

var _ consignmentnote.ReopenRepository = (*FakeReopenRepository)(nil)

// Add satisfies [consignmentnote.ReopenRepository]: the later reopen is kept.
func (r *FakeReopenRepository) Add(_ context.Context, _ tenant.ID, orderID consignmentnote.OrderID, reopenedAt time.Time, _ membership.ID) error {
	if cur, ok := r.At[orderID]; !ok || reopenedAt.After(cur) {
		r.At[orderID] = reopenedAt
	}
	return nil
}

// GetByOrderID satisfies [consignmentnote.ReopenRepository].
func (r *FakeReopenRepository) GetByOrderID(_ context.Context, _ tenant.ID, orderID consignmentnote.OrderID) (time.Time, bool, error) {
	at, ok := r.At[orderID]
	return at, ok, nil
}

// FakeOrderNotesLocker is an in-memory [consignmentnote.OrderNotesLocker]: it serialises nothing (the fakes run one
// writer at a time) and records the orders locked, in order, so a test can assert a writer took the lock.
type FakeOrderNotesLocker struct {
	Locked []consignmentnote.OrderID
}

var _ consignmentnote.OrderNotesLocker = (*FakeOrderNotesLocker)(nil)

// LockOrderNotes satisfies [consignmentnote.OrderNotesLocker].
func (l *FakeOrderNotesLocker) LockOrderNotes(_ context.Context, _ tenant.ID, orderID consignmentnote.OrderID) error {
	l.Locked = append(l.Locked, orderID)
	return nil
}

// FakeCancellationRepository is an in-memory [consignmentnote.CancellationRepository]: the first cancel per order.
type FakeCancellationRepository struct {
	ByOrder map[consignmentnote.OrderID]consignmentnote.OrderCancellation
}

// NewFakeCancellationRepository constructs an empty fake.
func NewFakeCancellationRepository() *FakeCancellationRepository {
	return &FakeCancellationRepository{ByOrder: make(map[consignmentnote.OrderID]consignmentnote.OrderCancellation)}
}

var _ consignmentnote.CancellationRepository = (*FakeCancellationRepository)(nil)

// Add satisfies [consignmentnote.CancellationRepository]: a cancel already recorded is kept.
func (r *FakeCancellationRepository) Add(_ context.Context, _ tenant.ID, orderID consignmentnote.OrderID, c consignmentnote.OrderCancellation) error {
	if _, ok := r.ByOrder[orderID]; !ok {
		r.ByOrder[orderID] = c
	}
	return nil
}

// GetByOrderID satisfies [consignmentnote.CancellationRepository].
func (r *FakeCancellationRepository) GetByOrderID(_ context.Context, _ tenant.ID, orderID consignmentnote.OrderID) (consignmentnote.OrderCancellation, bool, error) {
	c, ok := r.ByOrder[orderID]
	return c, ok, nil
}
