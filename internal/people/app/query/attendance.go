package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// The states of the caller's business day.
const (
	StateNotStarted = "not_started"
	StateWorking    = "working"
	StateEnded      = "ended"
)

// DayView is one stored day.
type DayView struct {
	ID                 string
	Member             string
	BusinessDate       time.Time
	StartedAt, EndedAt time.Time
	LateMinutes        int
	WorkedMinutes      int
	StartNote, EndNote string
}

func dayView(d *attendance.Day) DayView {
	s := d.Snapshot()
	return DayView{
		ID: string(s.ID), Member: s.Member, BusinessDate: s.BusinessDate, StartedAt: s.StartedAt, EndedAt: s.EndedAt,
		LateMinutes: s.LateMinutes, WorkedMinutes: s.WorkedMinutes, StartNote: s.StartNote, EndNote: s.EndNote,
	}
}

// TodayView is the caller's business day and what the calendar says about it.
type TodayView struct {
	BusinessDate    time.Time
	State           string
	Day             DayView // zero until started
	WorkStartMinute int
	Holiday         string
	WeeklyOff       bool
}

// DayReadModel reads stored days.
type DayReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id attendance.ID) (*attendance.Day, error)
	GetByMemberDate(ctx context.Context, tenantID tenancy.ID, member string, date time.Time) (*attendance.Day, error)
}

// TodayQuery names whose day.
type TodayQuery struct {
	TenantID tenancy.ID
	Member   string
}

// GetDayQuery names one day.
type GetDayQuery struct {
	TenantID tenancy.ID
	ID       attendance.ID
}

// TodayHandler reads the caller's business day.
type TodayHandler struct {
	days     DayReadModel
	policies PolicyLoader
	holidays HolidayLoader
	now      func() time.Time
	offset   int
}

// NewTodayHandler wires the handler.
func NewTodayHandler(days DayReadModel, policies PolicyLoader, holidays HolidayLoader, now func() time.Time, offsetMinutes int) TodayHandler {
	if days == nil || policies == nil || holidays == nil || now == nil {
		panic("query: NewTodayHandler dependencies required")
	}
	return TodayHandler{days: days, policies: policies, holidays: holidays, now: now, offset: offsetMinutes}
}

// Handle answers today.
func (h TodayHandler) Handle(ctx context.Context, q TodayQuery) (TodayView, error) {
	tenantID, member := q.TenantID, q.Member
	today := expiry.BusinessDay(h.now(), h.offset)
	policy, err := h.policies.GetByID(ctx, tenantID)
	if err != nil {
		return TodayView{}, fmt.Errorf("today: policy: %w", err)
	}
	holidays, err := h.holidays.ListInRange(ctx, tenantID, today, today)
	if err != nil {
		return TodayView{}, fmt.Errorf("today: holidays: %w", err)
	}
	calendar := workdaypolicy.Calendar{Policy: policy.Settings(), Holidays: map[string]string{}}
	out := TodayView{BusinessDate: today, State: StateNotStarted, WorkStartMinute: calendar.Policy.WorkStartMinute}
	for _, holiday := range holidays {
		if s := holiday.Snapshot(); s.Active {
			out.Holiday = s.Name
		}
	}
	out.WeeklyOff = calendar.Kind(today) == workdaypolicy.WeeklyOff
	d, err := h.days.GetByMemberDate(ctx, tenantID, member, today)
	if errors.Is(err, attendance.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return TodayView{}, fmt.Errorf("today: %w", err)
	}
	out.Day, out.State = dayView(d), StateWorking
	if !out.Day.EndedAt.IsZero() {
		out.State = StateEnded
	}
	return out, nil
}

// DayLister reads one member's days in a date range, by business date.
type DayLister interface {
	ListByMember(ctx context.Context, q ListDaysQuery) (pagination.Page[*attendance.Day], error)
}

// ListDaysQuery is one page of a member's days; From and To are inclusive.
type ListDaysQuery struct {
	TenantID    tenancy.ID
	Member      string
	From, To    time.Time
	OldestFirst bool
	Cursor      pagination.Cursor
	PageSize    int
}

// ListDaysHandler lists days.
type ListDaysHandler struct{ days DayLister }

// NewListDaysHandler wires the handler.
func NewListDaysHandler(days DayLister) ListDaysHandler {
	if days == nil {
		panic("query: NewListDaysHandler days required")
	}
	return ListDaysHandler{days: days}
}

// Handle answers the page.
func (h ListDaysHandler) Handle(ctx context.Context, q ListDaysQuery) (pagination.Page[DayView], error) {
	page, err := h.days.ListByMember(ctx, q)
	if err != nil {
		return pagination.Page[DayView]{}, fmt.Errorf("list days: %w", err)
	}
	out := pagination.Page[DayView]{Items: make([]DayView, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
	for _, d := range page.Items {
		out.Items = append(out.Items, dayView(d))
	}
	return out, nil
}

// GetDayHandler reads one day.
type GetDayHandler struct{ days DayReadModel }

// NewGetDayHandler wires the handler.
func NewGetDayHandler(days DayReadModel) GetDayHandler {
	if days == nil {
		panic("query: NewGetDayHandler days required")
	}
	return GetDayHandler{days: days}
}

// Handle answers the day.
func (h GetDayHandler) Handle(ctx context.Context, q GetDayQuery) (DayView, error) {
	d, err := h.days.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return DayView{}, fmt.Errorf("get day: %w", err)
	}
	return dayView(d), nil
}
