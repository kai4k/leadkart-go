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
// lock the pack's create and the reopen's withdraw take, then reads the order's recorded reopen. A pack recorded on the note
// while the attempt ran (T8 re-review 2) is applied to the failed note first, so the reopen is judged against the pack
// the note then serves.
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
			// a pack recorded while the attempt ran (T8 re-review 2): the failed note now serves it
			repacked, err := cn.ApplyPendingRepack()
			if err != nil {
				return false, err
			}
			withdrew := reopened && cn.Withdraw(reopenedAt) // only a note whose pack (now) is before the reopen
			return failed || repacked || withdrew, nil
		})
	})
	if err != nil {
		return fmt.Errorf("fail dispatch: %w", err)
	}
	return nil
}

// CancelForOrderCommand fails the note of an order that was cancelled.
type CancelForOrderCommand struct {
	TenantID    tenant.ID
	OrderID     consignmentnote.OrderID
	Reason      string
	CancelledBy membership.ID
	// CancelledAt is the cancel's moment (orders.order_cancelled.v1); zero means now.
	CancelledAt time.Time
	// NoteExpected says the order was cancelled at a state whose note exists or is being made (packed or later): a note
	// not yet there is [consignmentnote.ErrNotFound], and the caller waits for it, instead of a recorded cancel.
	NoteExpected bool
}

// CancelForOrderResult names the note the cancel failed; empty when there was none and the cancel was recorded.
type CancelForOrderResult struct {
	ConsignmentNoteID consignmentnote.ID
}

// CancelForOrderHandler fails a note whose order was cancelled, from any non-terminal status. With no note, the cancel
// is recorded (apply credit plan 2 T8 review minor 3): a reopened order's first pack that reaches Dispatch after the
// cancel finds it and lands failed. It runs in one transaction that first takes the order's note lock, the lock the
// pack's create takes, so the cancel and the create see each other.
type CancelForOrderHandler struct {
	uow           pg.UnitOfWork
	notes         consignmentnote.Repository
	lock          consignmentnote.OrderNotesLocker
	cancellations consignmentnote.CancellationRepository
	now           func() time.Time
}

// NewCancelForOrderHandler wires the handler. Every dependency is required.
func NewCancelForOrderHandler(uow pg.UnitOfWork, notes consignmentnote.Repository, lock consignmentnote.OrderNotesLocker,
	cancellations consignmentnote.CancellationRepository, now func() time.Time,
) CancelForOrderHandler {
	if uow == nil || notes == nil || lock == nil || cancellations == nil || now == nil {
		panic("command: NewCancelForOrderHandler requires the unit of work, the notes, the order's note lock, the cancel record and now")
	}
	return CancelForOrderHandler{uow: uow, notes: notes, lock: lock, cancellations: cancellations, now: now}
}

// Handle fails the order's note; a delivered note is the domain's refusal (goods handed over: a human resolves it). With
// no note, an expected one is [consignmentnote.ErrNotFound]; otherwise the cancel is recorded.
func (h CancelForOrderHandler) Handle(ctx context.Context, cmd CancelForOrderCommand) (CancelForOrderResult, error) {
	var out CancelForOrderResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.lock.LockOrderNotes(ctx, cmd.TenantID, cmd.OrderID); err != nil { // before any note row lock
			return fmt.Errorf("lock the order's notes: %w", err)
		}
		note, err := h.notes.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
		switch {
		case errors.Is(err, consignmentnote.ErrNotFound) && cmd.NoteExpected:
			return err
		case errors.Is(err, consignmentnote.ErrNotFound):
			at := cmd.CancelledAt
			if at.IsZero() {
				at = h.now()
			}
			return h.cancellations.Add(ctx, cmd.TenantID, cmd.OrderID, consignmentnote.OrderCancellation{Reason: cmd.Reason, By: cmd.CancelledBy, At: at})
		case err != nil:
			return fmt.Errorf("load consignment note: %w", err)
		}
		out.ConsignmentNoteID = note.ID()
		return h.notes.UpdateByID(ctx, cmd.TenantID, note.ID(), func(cn *consignmentnote.ConsignmentNote) (bool, error) {
			prior := cn.Status()
			if err := cn.CancelForOrder(cmd.Reason, cmd.CancelledBy, h.now()); err != nil {
				return false, err
			}
			return cn.Status() != prior, nil
		})
	})
	if err != nil {
		return CancelForOrderResult{}, fmt.Errorf("dispatch cancel_for_order: %w", err)
	}
	return out, nil
}
