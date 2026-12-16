package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Status-transition handlers are single-aggregate UpdateFn commands (TDL
// canon): each loads → mutates → persists ONE ConsignmentNote via
// notes.UpdateByID, which already owns its transaction (repository-owns-tx,
// ADR 0004). No pg.UnitOfWork wrapper — a WithinTx around a single
// UpdateByID is redundant ceremony (ADR 0067 UoW audit). The multi-write
// CreateConsignmentNote and WithdrawForReopen commands (a note and the order's reopen record) keep the UoW. The dispatch itself is a saga
// (request_dispatch.go, settle_dispatch.go; design X4E §2): no handler here spans modules.

// ----- MarkInTransit --------------------------------------------------------

// MarkInTransitCommand drives the dispatched → in_transit transition.
type MarkInTransitCommand struct {
	TenantID                 tenant.ID
	ConsignmentNoteID        consignmentnote.ID
	TransitionedByMembership membership.ID
}

// MarkInTransitHandler runs the dispatched → in_transit transition.
type MarkInTransitHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewMarkInTransitHandler wires the handler.
func NewMarkInTransitHandler(notes consignmentnote.Repository, now func() time.Time) MarkInTransitHandler {
	if now == nil {
		panic("command: NewMarkInTransitHandler now required")
	}
	return MarkInTransitHandler{notes: notes, now: now}
}

// Handle executes the transition.
func (h MarkInTransitHandler) Handle(ctx context.Context, cmd MarkInTransitCommand) error {
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		priorStatus := cn.Status()
		if err := cn.MarkInTransit(cmd.TransitionedByMembership, h.now()); err != nil {
			return false, err
		}
		return cn.Status() != priorStatus, nil
	})
}

// ----- MarkDelivered --------------------------------------------------------

// MarkDeliveredCommand drives the terminal-success transition. The
// emitted ConsignmentDeliveredV1 is the saga input the Orders module's
// subscriber consumes per ADR 0063 §4.
type MarkDeliveredCommand struct {
	TenantID                 tenant.ID
	ConsignmentNoteID        consignmentnote.ID
	TransitionedByMembership membership.ID
}

// MarkDeliveredHandler runs the terminal-success transition.
type MarkDeliveredHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewMarkDeliveredHandler wires the handler.
func NewMarkDeliveredHandler(notes consignmentnote.Repository, now func() time.Time) MarkDeliveredHandler {
	if now == nil {
		panic("command: NewMarkDeliveredHandler now required")
	}
	return MarkDeliveredHandler{notes: notes, now: now}
}

// Handle executes the transition.
func (h MarkDeliveredHandler) Handle(ctx context.Context, cmd MarkDeliveredCommand) error {
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		priorStatus := cn.Status()
		if err := cn.MarkDelivered(cmd.TransitionedByMembership, h.now()); err != nil {
			return false, err
		}
		return cn.Status() != priorStatus, nil
	})
}

// ----- MarkFailed -----------------------------------------------------------

// MarkFailedCommand drives the terminal-failure transition.
type MarkFailedCommand struct {
	TenantID                 tenant.ID
	ConsignmentNoteID        consignmentnote.ID
	Reason                   string
	TransitionedByMembership membership.ID
}

// MarkFailedHandler runs the terminal-failure transition.
type MarkFailedHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewMarkFailedHandler wires the handler.
func NewMarkFailedHandler(notes consignmentnote.Repository, now func() time.Time) MarkFailedHandler {
	if now == nil {
		panic("command: NewMarkFailedHandler now required")
	}
	return MarkFailedHandler{notes: notes, now: now}
}

// ErrTerminal is the sentinel surfaced when an upstream caller tries
// to fail/transition an already-terminal ConsignmentNote.
var ErrTerminal = errors.New("dispatch: consignment note is terminal")

// Handle executes the transition.
func (h MarkFailedHandler) Handle(ctx context.Context, cmd MarkFailedCommand) error {
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		priorStatus := cn.Status()
		if err := cn.MarkFailed(cmd.Reason, cmd.TransitionedByMembership, h.now()); err != nil {
			return false, err
		}
		return cn.Status() != priorStatus, nil
	})
}

// ----- WithdrawForReopen ----------------------------------------------------

// WithdrawForReopenCommand is an order sent back to quotation at ReopenedAt while it was packed
// (orders.order_reopened.v1, prior_state packed).
type WithdrawForReopenCommand struct {
	TenantID   tenant.ID
	OrderID    consignmentnote.OrderID
	ReopenedAt time.Time
	// By reopened the order (the reopen record's author).
	By membership.ID
}

// WithdrawForReopenHandler records the order's reopen and withdraws its note when the note serves a pack before the
// reopen (apply credit plan 2 T8, F7), in one transaction that first takes the order's note lock. With no note yet, the recorded reopen makes that pack's
// late create land withdrawn; a note of a later pack (the order was packed again first) is kept.
type WithdrawForReopenHandler struct {
	uow     pg.UnitOfWork
	notes   consignmentnote.Repository
	lock    consignmentnote.OrderNotesLocker
	reopens consignmentnote.ReopenRepository
}

// NewWithdrawForReopenHandler wires the handler. Every dependency is required.
func NewWithdrawForReopenHandler(uow pg.UnitOfWork, notes consignmentnote.Repository, lock consignmentnote.OrderNotesLocker, reopens consignmentnote.ReopenRepository) WithdrawForReopenHandler {
	if uow == nil || notes == nil || lock == nil || reopens == nil {
		panic("command: NewWithdrawForReopenHandler requires the unit of work, the notes, the order's note lock and the reopen record")
	}
	return WithdrawForReopenHandler{uow: uow, notes: notes, lock: lock, reopens: reopens}
}

// Handle reports whether the note was withdrawn.
func (h WithdrawForReopenHandler) Handle(ctx context.Context, cmd WithdrawForReopenCommand) (bool, error) {
	if cmd.ReopenedAt.IsZero() {
		return false, fmt.Errorf("%w: reopened_at required", consignmentnote.ErrInvalid)
	}
	var withdrew bool
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.lock.LockOrderNotes(ctx, cmd.TenantID, cmd.OrderID); err != nil { // before any note row lock
			return fmt.Errorf("lock the order's notes: %w", err)
		}
		if err := h.reopens.Add(ctx, cmd.TenantID, cmd.OrderID, cmd.ReopenedAt, cmd.By); err != nil {
			return fmt.Errorf("record the reopen: %w", err)
		}
		note, err := h.notes.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
		switch {
		case errors.Is(err, consignmentnote.ErrNotFound):
			return nil // the pack's create, when it comes, finds the reopen
		case err != nil:
			return fmt.Errorf("load consignment note: %w", err)
		}
		return h.notes.UpdateByID(ctx, cmd.TenantID, note.ID(), func(cn *consignmentnote.ConsignmentNote) (bool, error) {
			withdrew = cn.Withdraw(cmd.ReopenedAt)
			return withdrew, nil
		})
	})
	if err != nil {
		return false, fmt.Errorf("dispatch withdraw_for_reopen: %w", err)
	}
	return withdrew, nil
}
