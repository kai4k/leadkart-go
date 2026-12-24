// Package command holds the people command handlers.
package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// ChangeWorkdayPolicyCommand changes the company's workday rules (people.configure).
type ChangeWorkdayPolicyCommand struct {
	TenantID        tenancy.ID
	ExpectedVersion int64
	Changes         workdaypolicy.Changes
}

// ChangeWorkdayPolicyHandler changes the rules.
type ChangeWorkdayPolicyHandler struct {
	policies workdaypolicy.Repository
	now      func() time.Time
}

// NewChangeWorkdayPolicyHandler wires the handler.
func NewChangeWorkdayPolicyHandler(policies workdaypolicy.Repository, now func() time.Time) ChangeWorkdayPolicyHandler {
	if policies == nil || now == nil {
		panic("command: NewChangeWorkdayPolicyHandler policies and now required")
	}
	return ChangeWorkdayPolicyHandler{policies: policies, now: now}
}

// Handle applies the change.
func (h ChangeWorkdayPolicyHandler) Handle(ctx context.Context, cmd ChangeWorkdayPolicyCommand) error {
	err := h.policies.UpdateByID(ctx, cmd.TenantID, func(p *workdaypolicy.Policy) (bool, error) {
		return p.Change(cmd.ExpectedVersion, cmd.Changes, h.now())
	})
	if err != nil {
		return fmt.Errorf("change workday policy: %w", err)
	}
	return nil
}

// holidayWriter is what the holiday handlers share.
type holidayWriter struct {
	holidays holiday.Repository
	now      func() time.Time
}

func newHolidayWriter(holidays holiday.Repository, now func() time.Time) holidayWriter {
	if holidays == nil || now == nil {
		panic("command: holiday holidays and now required")
	}
	return holidayWriter{holidays: holidays, now: now}
}

func (h holidayWriter) update(ctx context.Context, what string, tenantID tenancy.ID, id holiday.ID, fn func(*holiday.Holiday) (bool, error)) error {
	if err := h.holidays.UpdateByID(ctx, tenantID, id, fn); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// AddHolidayCommand adds a day to the calendar (people.configure).
type AddHolidayCommand struct {
	TenantID tenancy.ID
	OnDate   time.Time
	Name     string
	Kind     holiday.Kind
}

// AddHolidayHandler adds holidays.
type AddHolidayHandler struct {
	holidayWriter
	newID func() holiday.ID
}

// NewAddHolidayHandler wires the handler.
func NewAddHolidayHandler(holidays holiday.Repository, now func() time.Time, newID func() holiday.ID) AddHolidayHandler {
	if newID == nil {
		panic("command: NewAddHolidayHandler newID required")
	}
	return AddHolidayHandler{holidayWriter: newHolidayWriter(holidays, now), newID: newID}
}

// Handle stores the holiday and returns its id.
func (h AddHolidayHandler) Handle(ctx context.Context, cmd AddHolidayCommand) (holiday.ID, error) {
	day, err := holiday.New(h.newID(), cmd.TenantID, cmd.OnDate, cmd.Name, cmd.Kind, h.now())
	if err != nil {
		return "", fmt.Errorf("add holiday: %w", err)
	}
	if err := h.holidays.Add(ctx, day); err != nil {
		return "", fmt.Errorf("add holiday: %w", err)
	}
	return day.Snapshot().ID, nil
}

// RenameHolidayCommand renames a holiday.
type RenameHolidayCommand struct {
	TenantID tenancy.ID
	ID       holiday.ID
	Name     string
}

// RenameHolidayHandler renames holidays.
type RenameHolidayHandler struct{ holidayWriter }

// NewRenameHolidayHandler wires the handler.
func NewRenameHolidayHandler(holidays holiday.Repository, now func() time.Time) RenameHolidayHandler {
	return RenameHolidayHandler{newHolidayWriter(holidays, now)}
}

// Handle renames.
func (h RenameHolidayHandler) Handle(ctx context.Context, cmd RenameHolidayCommand) error {
	return h.update(ctx, "rename holiday", cmd.TenantID, cmd.ID, func(d *holiday.Holiday) (bool, error) {
		return d.Rename(cmd.Name, h.now())
	})
}

// DeactivateHolidayCommand takes a holiday out of the calendar.
type DeactivateHolidayCommand struct {
	TenantID tenancy.ID
	ID       holiday.ID
	Reason   string
}

// DeactivateHolidayHandler deactivates holidays.
type DeactivateHolidayHandler struct{ holidayWriter }

// NewDeactivateHolidayHandler wires the handler.
func NewDeactivateHolidayHandler(holidays holiday.Repository, now func() time.Time) DeactivateHolidayHandler {
	return DeactivateHolidayHandler{newHolidayWriter(holidays, now)}
}

// Handle deactivates.
func (h DeactivateHolidayHandler) Handle(ctx context.Context, cmd DeactivateHolidayCommand) error {
	return h.update(ctx, "deactivate holiday", cmd.TenantID, cmd.ID, func(d *holiday.Holiday) (bool, error) {
		return d.Deactivate(cmd.Reason, h.now())
	})
}

// ReactivateHolidayCommand puts a holiday back.
type ReactivateHolidayCommand struct {
	TenantID tenancy.ID
	ID       holiday.ID
}

// ReactivateHolidayHandler reactivates holidays.
type ReactivateHolidayHandler struct{ holidayWriter }

// NewReactivateHolidayHandler wires the handler.
func NewReactivateHolidayHandler(holidays holiday.Repository, now func() time.Time) ReactivateHolidayHandler {
	return ReactivateHolidayHandler{newHolidayWriter(holidays, now)}
}

// Handle reactivates; [holiday.ErrDateTaken] when another holiday took the date meanwhile.
func (h ReactivateHolidayHandler) Handle(ctx context.Context, cmd ReactivateHolidayCommand) error {
	return h.update(ctx, "reactivate holiday", cmd.TenantID, cmd.ID, func(d *holiday.Holiday) (bool, error) {
		return d.Reactivate(h.now()), nil
	})
}
