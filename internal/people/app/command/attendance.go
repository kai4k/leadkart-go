package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// nightShiftEndMinute is the civil minute until which a day end still closes yesterday's open day (06:00).
const nightShiftEndMinute = 360

// workdayRules reads a company's current rules.
type workdayRules interface {
	GetByID(ctx context.Context, tenantID tenancy.ID) (*workdaypolicy.Policy, error)
}

// DayCommand starts or ends the caller's own day (people.attendance.record).
type DayCommand struct {
	TenantID tenancy.ID
	Member   string
	Note     string
}

// StartDayHandler starts the business day.
type StartDayHandler struct {
	days     attendance.Repository
	policies workdayRules
	now      func() time.Time
	newID    func() attendance.ID
	offset   int
}

// NewStartDayHandler wires the handler; offsetMinutes is the company's civil time east of UTC.
func NewStartDayHandler(days attendance.Repository, policies workdayRules, now func() time.Time, newID func() attendance.ID, offsetMinutes int) StartDayHandler {
	if days == nil || policies == nil || now == nil || newID == nil {
		panic("command: NewStartDayHandler dependencies required")
	}
	return StartDayHandler{days: days, policies: policies, now: now, newID: newID, offset: offsetMinutes}
}

// Handle stores today's day.
func (h StartDayHandler) Handle(ctx context.Context, cmd DayCommand) error {
	rules, err := h.policies.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("start day: %w", err)
	}
	now := h.now()
	d, err := attendance.NewDay(h.newID(), cmd.TenantID, cmd.Member, expiry.BusinessDay(now, h.offset), now, cmd.Note, rules.Settings(), h.offset)
	if err != nil {
		return fmt.Errorf("start day: %w", err)
	}
	if err := h.days.Add(ctx, d); err != nil {
		return fmt.Errorf("start day: %w", err)
	}
	return nil
}

// EndDayHandler ends the open day.
type EndDayHandler struct {
	days   attendance.Repository
	now    func() time.Time
	offset int
}

// NewEndDayHandler wires the handler.
func NewEndDayHandler(days attendance.Repository, now func() time.Time, offsetMinutes int) EndDayHandler {
	if days == nil || now == nil {
		panic("command: NewEndDayHandler dependencies required")
	}
	return EndDayHandler{days: days, now: now, offset: offsetMinutes}
}

// Handle ends today's day, or before 06:00 yesterday's when today has none.
func (h EndDayHandler) Handle(ctx context.Context, cmd DayCommand) error {
	now := h.now()
	today := expiry.BusinessDay(now, h.offset)
	d, err := h.days.GetByMemberDate(ctx, cmd.TenantID, cmd.Member, today)
	if errors.Is(err, attendance.ErrNotFound) && now.Sub(expiry.DayStart(today, h.offset)) < nightShiftEndMinute*time.Minute {
		d, err = h.days.GetByMemberDate(ctx, cmd.TenantID, cmd.Member, today.AddDate(0, 0, -1))
	}
	if errors.Is(err, attendance.ErrNotFound) {
		return fmt.Errorf("end day: %w", attendance.ErrNotStarted)
	}
	if err != nil {
		return fmt.Errorf("end day: %w", err)
	}
	err = h.days.UpdateByID(ctx, cmd.TenantID, d.Snapshot().ID, func(d *attendance.Day) (bool, error) {
		return true, d.End(now, cmd.Note)
	})
	if err != nil {
		return fmt.Errorf("end day: %w", err)
	}
	return nil
}
