package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The three handlers below end a dispatch attempt (design X4E §2). Each is one UpdateByID on the note and
// guarded by the note's own state and attempt id: an answer for another attempt, or for a note no longer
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

// FailDispatchHandler settles an attempt as dispatch_failed.
type FailDispatchHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewFailDispatchHandler wires the handler.
func NewFailDispatchHandler(notes consignmentnote.Repository, now func() time.Time) FailDispatchHandler {
	if notes == nil || now == nil {
		panic("command: NewFailDispatchHandler notes and now required")
	}
	return FailDispatchHandler{notes: notes, now: now}
}

// Handle moves a dispatching note of this attempt to dispatch_failed with the code.
func (h FailDispatchHandler) Handle(ctx context.Context, cmd FailDispatchCommand) error {
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return cn.FailDispatch(cmd.AttemptID, cmd.Code, h.now())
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
