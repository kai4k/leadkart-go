package consignmentnote

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no row for the (tenantID, id) pair. Map to HTTP 404.
var ErrNotFound = errors.New("consignmentnote: not found")

// ErrAlreadyExistsForOrder — partial-unique invariant: at most one
// ConsignmentNote per Order. Re-creating from a retried OrderPacked
// subscriber surfaces this; the subscriber treats it as success
// (idempotent — the slot already exists).
var ErrAlreadyExistsForOrder = errors.New("consignmentnote: already exists for order")

// Repository persists [ConsignmentNote] aggregates.
type Repository interface {
	// Add persists a brand-new note (status=pending). Returns
	// [ErrAlreadyExistsForOrder] when the partial unique index on
	// (tenant_id, order_id) catches a duplicate.
	Add(ctx context.Context, cn *ConsignmentNote) error

	// GetByID returns the aggregate or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*ConsignmentNote, error)

	// GetByOrderID returns the (zero or one) note attached to an order.
	// [ErrNotFound] when no note exists.
	GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID OrderID) (*ConsignmentNote, error)

	// UpdateByID runs mutator inside a UoW tx; (true, nil) persists +
	// drains events; (false, nil) is a no-op; non-nil err rolls back.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID,
		mutator func(*ConsignmentNote) (bool, error)) error
}

// OrderNotesLocker is the order's note lock (apply credit plan 2 T8, F7): a transaction-scoped lock on the (tenant,
// order) pair, held until the transaction on ctx (required) ends. Every writer that decides an order's note by the
// order's recorded facts (the pack's create, the reopen's withdraw, a dispatch failure, a cancel) takes it first, before
// it reads the reopen record or locks the note row, so they run one after the other and each sees what the other
// committed; there may be no note and no reopen row yet to lock. Lock order: this lock, then the note row; no writer
// takes them the other way round.
type OrderNotesLocker interface {
	// LockOrderNotes takes the order's note lock for the rest of the transaction on ctx.
	LockOrderNotes(ctx context.Context, tenantID tenant.ID, orderID OrderID) error
}

// ReopenRepository is Dispatch's record of the latest reopen of each order (dispatch.order_reopens, apply credit plan 2
// T8): an order sent back to quotation before its first pack's note exists is remembered here, so that note, created
// late, lands withdrawn (F7). Its callers read and write it under the order's note lock ([OrderNotesLocker]), in the
// transaction on ctx (required).
type ReopenRepository interface {
	// Add records a reopen of the order at reopenedAt by by, keeping the later of it and one already recorded (the row's
	// author stays the first reopen's).
	Add(ctx context.Context, tenantID tenant.ID, orderID OrderID, reopenedAt time.Time, by membership.ID) error
	// GetByOrderID returns the latest recorded reopen of the order; false when the order was never reopened.
	GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID OrderID) (time.Time, bool, error)
}

// OrderCancellation is an order's cancel as Dispatch records it when the cancel finds no note (apply credit plan 2 T8
// review minor 3): Reason and By as orders.order_cancelled.v1 names them, At its moment.
type OrderCancellation struct {
	Reason string
	By     membership.ID
	At     time.Time
}

// CancellationRepository is Dispatch's record of the orders cancelled before their note existed
// (dispatch.order_cancellations). A reopened order's first pack may reach Dispatch after its cancel (the reopen, the
// cancel at quotation and the pack's create reach different handlers in any order); that late create finds the cancel
// here and makes the note failed, as the cancel would have. Its callers read and write it under the order's note lock
// ([OrderNotesLocker]), in the transaction on ctx (required). A cancel is recorded once and never changed or deleted.
type CancellationRepository interface {
	// Add records the order's cancel; one already recorded is kept (a redelivery).
	Add(ctx context.Context, tenantID tenant.ID, orderID OrderID, c OrderCancellation) error
	// GetByOrderID returns the order's recorded cancel; false when none is recorded.
	GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID OrderID) (OrderCancellation, bool, error)
}
