package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The three handlers below end a dispatch attempt (design X4E §2). Each is one UpdateByID on the note (the failure's
// under the order's note lock, beside the order's recorded reopen) and guarded by the note's own state and attempt id: an answer for another attempt, or for a note no longer
// dispatching, changes nothing, so a redelivery or a late answer is absorbed.

// CompleteDispatchCommand is Orders' answer that the goods left: the order is dispatched and the stock shipped.
type CompleteDispatchCommand struct {
	TenantID          tenant.ID
	ConsignmentNoteID consignmentnote.ID
	AttemptID         string
}

// CompleteDispatchHandler settles an attempt as dispatched.
type CompleteDispatchHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewCompleteDispatchHandler wires the handler.
func NewCompleteDispatchHandler(notes consignmentnote.Repository, now func() time.Time) CompleteDispatchHandler {
	if notes == nil || now == nil {
		panic("command: NewCompleteDispatchHandler notes and now required")
	}
	return CompleteDispatchHandler{notes: notes, now: now}
}

// Handle moves a dispatching note of this attempt to dispatched.
func (h CompleteDispatchHandler) Handle(ctx context.Context, cmd CompleteDispatchCommand) error {
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return cn.CompleteDispatch(cmd.AttemptID, h.now()), nil
	})
	if err != nil {
		return fmt.Errorf("complete dispatch: %w", err)
	}
	return nil
}

// FailDispatchCommand is Orders' answer that the attempt was refused, with the refusing module's code.
type FailDispatchCommand struct {
	TenantID          tenant.ID
	ConsignmentNoteID consignmentnote.ID
	AttemptID         string
	Code              consignmentnote.FailureCode
}

// FailDispatchHandler settles an attempt as dispatch_failed. A note of an order sent back to quotation while it was
// dispatching (the reopen's withdraw skips a dispatching note, and records the reopen) is withdrawn as it fails (apply
// credit plan 2 T8 review important 2): the failure runs in one transaction that first takes the order's note lock, the
// lock the pack's create and the reopen's withdraw take, then reads the order's recorded reopen.
type FailDispatchHandler struct {
	uow     pg.UnitOfWork
	notes   consignmentnote.Repository
	lock    consignmentnote.OrderNotesLocker
	reopens consignmentnote.ReopenRepository
	now     func() time.Time
}

// NewFailDispatchHandler wires the handler. Every dependency is required.
func NewFailDispatchHandler(uow pg.UnitOfWork, notes consignmentnote.Repository, lock consignmentnote.OrderNotesLocker,
	reopens consignmentnote.ReopenRepository, now func() time.Time,
) FailDispatchHandler {
	if uow == nil || notes == nil || lock == nil || reopens == nil || now == nil {
		panic("command: NewFailDispatchHandler requires the unit of work, the notes, the order's note lock, the reopen record and now")
	}
	return FailDispatchHandler{uow: uow, notes: notes, lock: lock, reopens: reopens, now: now}
}

// Handle moves a dispatching note of this attempt to dispatch_failed with the code; when the order's recorded reopen is
// after the pack the note serves, the failed note is withdrawn in the same transaction. The note is read first, unlocked,
// only to learn its order (an immutable fact); the lock order is the order's note lock, then the note row.
func (h FailDispatchHandler) Handle(ctx context.Context, cmd FailDispatchCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		note, err := h.notes.GetByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID)
		if err != nil {
			return err
		}
		if err := h.lock.LockOrderNotes(ctx, cmd.TenantID, note.OrderID()); err != nil {
			return fmt.Errorf("lock the order's notes: %w", err)
		}
		reopenedAt, reopened, err := h.reopens.GetByOrderID(ctx, cmd.TenantID, note.OrderID())
		if err != nil {
			return fmt.Errorf("load the order's reopen: %w", err)
		}
		return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
			failed, err := cn.FailDispatch(cmd.AttemptID, cmd.Code, h.now())
			if err != nil {
				return false, err
			}
			withdrew := reopened && cn.Withdraw(reopenedAt) // only a note whose pack is before the reopen
			return failed || withdrew, nil
		})
	})
	if err != nil {
		return fmt.Errorf("fail dispatch: %w", err)
	}
	return nil
}

// CancelForOrderCommand fails the note of an order that was cancelled.
type CancelForOrderCommand struct {
	TenantID          tenant.ID
	ConsignmentNoteID consignmentnote.ID
	Reason            string
	CancelledBy       membership.ID
}

// CancelForOrderHandler fails a note whose order was cancelled, from any non-terminal status.
type CancelForOrderHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewCancelForOrderHandler wires the handler.
func NewCancelForOrderHandler(notes consignmentnote.Repository, now func() time.Time) CancelForOrderHandler {
	if notes == nil || now == nil {
		panic("command: NewCancelForOrderHandler notes and now required")
	}
	return CancelForOrderHandler{notes: notes, now: now}
}

// Handle fails the note; a delivered note is the domain's refusal (goods handed over: a human resolves it).
func (h CancelForOrderHandler) Handle(ctx context.Context, cmd CancelForOrderCommand) error {
	return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		prior := cn.Status()
		if err := cn.CancelForOrder(cmd.Reason, cmd.CancelledBy, h.now()); err != nil {
			return false, err
		}
		return cn.Status() != prior, nil
	})
}
