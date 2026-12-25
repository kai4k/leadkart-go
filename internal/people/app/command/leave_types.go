package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// leaveTypeWriter is what the changes of a stored leave type share.
type leaveTypeWriter struct {
	types leavetype.Repository
	now   func() time.Time
}

func newLeaveTypeWriter(types leavetype.Repository, now func() time.Time) leaveTypeWriter {
	if types == nil || now == nil {
		panic("command: leave type handler dependencies required")
	}
	return leaveTypeWriter{types: types, now: now}
}

func (h leaveTypeWriter) update(ctx context.Context, what string, tenantID tenancy.ID, id leavetype.ID,
	fn func(*leavetype.Type) (bool, error),
) error {
	if err := h.types.UpdateByID(ctx, tenantID, id, fn); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// AddLeaveTypeCommand adds a leave type (people.configure).
type AddLeaveTypeCommand struct {
	TenantID tenancy.ID
	Rules    leavetype.Rules
}

// AddLeaveTypeHandler adds leave types.
type AddLeaveTypeHandler struct {
	leaveTypeWriter
	newID func() leavetype.ID
}

// NewAddLeaveTypeHandler wires the handler.
func NewAddLeaveTypeHandler(types leavetype.Repository, now func() time.Time, newID func() leavetype.ID) AddLeaveTypeHandler {
	if newID == nil {
		panic("command: NewAddLeaveTypeHandler newID required")
	}
	return AddLeaveTypeHandler{leaveTypeWriter: newLeaveTypeWriter(types, now), newID: newID}
}

// Handle stores the type and returns its id.
func (h AddLeaveTypeHandler) Handle(ctx context.Context, cmd AddLeaveTypeCommand) (leavetype.ID, error) {
	t, err := leavetype.New(h.newID(), cmd.TenantID, cmd.Rules, h.now())
	if err != nil {
		return "", fmt.Errorf("add leave type: %w", err)
	}
	if err := h.types.Add(ctx, t); err != nil {
		return "", fmt.Errorf("add leave type: %w", err)
	}
	return t.Snapshot().ID, nil
}

// ChangeLeaveTypeCommand edits a type; Edit turns the stored rules into the new ones.
type ChangeLeaveTypeCommand struct {
	TenantID tenancy.ID
	ID       leavetype.ID
	Edit     func(leavetype.Rules) leavetype.Rules
}

// ChangeLeaveTypeHandler edits leave types.
type ChangeLeaveTypeHandler struct{ leaveTypeWriter }

// NewChangeLeaveTypeHandler wires the handler.
func NewChangeLeaveTypeHandler(types leavetype.Repository, now func() time.Time) ChangeLeaveTypeHandler {
	return ChangeLeaveTypeHandler{newLeaveTypeWriter(types, now)}
}

// Handle changes.
func (h ChangeLeaveTypeHandler) Handle(ctx context.Context, cmd ChangeLeaveTypeCommand) error {
	return h.update(ctx, "change leave type", cmd.TenantID, cmd.ID, func(t *leavetype.Type) (bool, error) {
		return t.Change(cmd.Edit(t.Snapshot().Rules), h.now())
	})
}

// LeaveTypeCommand names one leave type.
type LeaveTypeCommand struct {
	TenantID tenancy.ID
	ID       leavetype.ID
}

// DeactivateLeaveTypeHandler stops new applications of a type.
type DeactivateLeaveTypeHandler struct{ leaveTypeWriter }

// NewDeactivateLeaveTypeHandler wires the handler.
func NewDeactivateLeaveTypeHandler(types leavetype.Repository, now func() time.Time) DeactivateLeaveTypeHandler {
	return DeactivateLeaveTypeHandler{newLeaveTypeWriter(types, now)}
}

// Handle deactivates.
func (h DeactivateLeaveTypeHandler) Handle(ctx context.Context, cmd LeaveTypeCommand) error {
	return h.update(ctx, "deactivate leave type", cmd.TenantID, cmd.ID, func(t *leavetype.Type) (bool, error) {
		return t.Deactivate(h.now()), nil
	})
}

// ReactivateLeaveTypeHandler allows a type again.
type ReactivateLeaveTypeHandler struct{ leaveTypeWriter }

// NewReactivateLeaveTypeHandler wires the handler.
func NewReactivateLeaveTypeHandler(types leavetype.Repository, now func() time.Time) ReactivateLeaveTypeHandler {
	return ReactivateLeaveTypeHandler{newLeaveTypeWriter(types, now)}
}

// Handle reactivates; a code or name another type took meanwhile refuses it.
func (h ReactivateLeaveTypeHandler) Handle(ctx context.Context, cmd LeaveTypeCommand) error {
	return h.update(ctx, "reactivate leave type", cmd.TenantID, cmd.ID, func(t *leavetype.Type) (bool, error) {
		return t.Reactivate(h.now()), nil
	})
}
