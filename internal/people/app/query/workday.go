// Package query holds the people query handlers.
package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// WorkdayPolicyView is the workday rules as read.
type WorkdayPolicyView struct {
	Version           int64
	WorkStartMinute   int
	LateGraceMinutes  int
	HalfDayMinMinutes int
	FullDayMinMinutes int
	WeeklyOffWeekdays []int
	SaturdayOffWeeks  []int
	// LeaveYearStartMonth is 1 to 12.
	LeaveYearStartMonth int
	ReportMode          string
	ReportDueMinute     int
	UpdatedAt           time.Time
}

// HolidayView is one holiday as read.
type HolidayView struct {
	ID                 string
	OnDate             time.Time
	Name               string
	Kind               string
	Active             bool
	DeactivationReason string
}

// PolicyLoader loads a company's stored workday rules, or the defaults at version 0.
type PolicyLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID) (*workdaypolicy.Policy, error)
}

// HolidayLoader lists the holidays dated from..to inclusive, date order, inactive ones included.
type HolidayLoader interface {
	ListInRange(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*holiday.Holiday, error)
}

// GetWorkdayPolicyHandler reads the company's workday rules.
type GetWorkdayPolicyHandler struct{ policies PolicyLoader }

// NewGetWorkdayPolicyHandler wires the handler.
func NewGetWorkdayPolicyHandler(policies PolicyLoader) GetWorkdayPolicyHandler {
	if policies == nil {
		panic("query: NewGetWorkdayPolicyHandler policies required")
	}
	return GetWorkdayPolicyHandler{policies: policies}
}

// Handle answers the policy (the defaults at version 0 until one is stored).
func (h GetWorkdayPolicyHandler) Handle(ctx context.Context, tenantID tenancy.ID) (WorkdayPolicyView, error) {
	p, err := h.policies.GetByID(ctx, tenantID)
	if err != nil {
		return WorkdayPolicyView{}, fmt.Errorf("get workday policy: %w", err)
	}
	s := p.Settings()
	days := make([]int, len(s.WeeklyOffWeekdays))
	for i, d := range s.WeeklyOffWeekdays {
		days[i] = int(d)
	}
	return WorkdayPolicyView{
		Version: p.Version(), WorkStartMinute: s.WorkStartMinute, LateGraceMinutes: s.LateGraceMinutes,
		HalfDayMinMinutes: s.HalfDayMinMinutes, FullDayMinMinutes: s.FullDayMinMinutes,
		WeeklyOffWeekdays: days, SaturdayOffWeeks: append([]int{}, s.SaturdayOffWeeks...), LeaveYearStartMonth: int(s.LeaveYearStartMonth),
		ReportMode: string(s.ReportMode), ReportDueMinute: s.ReportDueMinute, UpdatedAt: p.UpdatedAt(),
	}, nil
}

// ListHolidaysQuery asks for one calendar year; year 0 is the current business year.
type ListHolidaysQuery struct {
	TenantID tenancy.ID
	Year     int
}

// ListHolidaysHandler lists a year's holidays.
type ListHolidaysHandler struct {
	holidays      HolidayLoader
	now           func() time.Time
	offsetMinutes int
}

// NewListHolidaysHandler wires the handler; offsetMinutes places "today" in the company's business day.
func NewListHolidaysHandler(holidays HolidayLoader, now func() time.Time, offsetMinutes int) ListHolidaysHandler {
	if holidays == nil || now == nil {
		panic("query: NewListHolidaysHandler holidays and now required")
	}
	return ListHolidaysHandler{holidays: holidays, now: now, offsetMinutes: offsetMinutes}
}

// Handle answers the year's holidays in date order, inactive ones included.
func (h ListHolidaysHandler) Handle(ctx context.Context, q ListHolidaysQuery) ([]HolidayView, error) {
	year := q.Year
	if year == 0 {
		year = expiry.BusinessDay(h.now(), h.offsetMinutes).Year()
	}
	days, err := h.holidays.ListInRange(ctx, q.TenantID,
		time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC), time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC))
	if err != nil {
		return nil, fmt.Errorf("list holidays: %w", err)
	}
	out := make([]HolidayView, 0, len(days))
	for _, d := range days {
		s := d.Snapshot()
		out = append(out, HolidayView{
			ID: string(s.ID), OnDate: s.OnDate, Name: s.Name, Kind: string(s.Kind),
			Active: s.Active, DeactivationReason: s.DeactivationReason,
		})
	}
	return out, nil
}
