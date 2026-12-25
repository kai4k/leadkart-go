package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// LeaveTypeGetter reads one leave type.
type LeaveTypeGetter interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id leavetype.ID) (*leavetype.Type, error)
}

// LeavePreviewQuery is what a member is about to ask for.
type LeavePreviewQuery struct {
	TenantID tenancy.ID
	Member   string
	TypeID   leavetype.ID
	Span     leaveaccount.Span
}

// DatedName is a holiday.
type DatedName struct {
	Date time.Time
	Name string
}

// LeavePreviewView is what applying would do.
type LeavePreviewView struct {
	HalfDays               int
	Holidays               []DatedName
	Unlimited              bool
	AvailableAfterHalfDays int
	Refusal                error // nil when applying would succeed
}

// LeavePreviewHandler answers a preview without filing anything.
type LeavePreviewHandler struct {
	types    LeaveTypeGetter
	read     LeaveAccountReader
	policies PolicyLoader
	holidays HolidayLoader
	now      func() time.Time
}

// NewLeavePreviewHandler wires the handler.
func NewLeavePreviewHandler(types LeaveTypeGetter, read LeaveAccountReader, policies PolicyLoader, holidays HolidayLoader, now func() time.Time) LeavePreviewHandler {
	if types == nil || read == nil || policies == nil || holidays == nil || now == nil {
		panic("query: NewLeavePreviewHandler dependencies required")
	}
	return LeavePreviewHandler{types: types, read: read, policies: policies, holidays: holidays, now: now}
}

// Handle runs the rules of applying on the account as it stands.
func (h LeavePreviewHandler) Handle(ctx context.Context, q LeavePreviewQuery) (LeavePreviewView, error) {
	out := LeavePreviewView{Holidays: []DatedName{}}
	t, err := h.types.GetByID(ctx, q.TenantID, q.TypeID)
	if err != nil {
		return out, fmt.Errorf("leave preview: type: %w", err)
	}
	policy, err := h.policies.GetByID(ctx, q.TenantID)
	if err != nil {
		return out, fmt.Errorf("leave preview: policy: %w", err)
	}
	cal := workdaypolicy.Calendar{Policy: policy.Settings()}
	holidays, err := h.holidays.ListInRange(ctx, q.TenantID, q.Span.From, q.Span.To)
	if err != nil {
		return out, fmt.Errorf("leave preview: holidays: %w", err)
	}
	cal.Holidays = holiday.PublicNames(holidays)
	for _, x := range holidays {
		if s := x.Snapshot(); s.Active && s.Kind == holiday.Public {
			out.Holidays = append(out.Holidays, DatedName{Date: s.OnDate, Name: s.Name})
		}
	}
	year, halfDays, err := leaveaccount.Count(cal, q.Span)
	if err != nil {
		out.Refusal = err
		return out, nil
	}
	accounts, err := h.read.Accounts(ctx, q.TenantID, []string{q.Member}, year)
	if err != nil {
		return out, fmt.Errorf("leave preview: account: %w", err)
	}
	a := accounts[q.Member]
	if a == nil {
		if a, err = leaveaccount.New("", q.TenantID, q.Member, year); err != nil {
			return out, fmt.Errorf("leave preview: %w", err)
		}
	}
	snap := t.Snapshot()
	b := a.Balance(snap.ID)
	out.HalfDays, out.Unlimited = halfDays, snap.Unlimited
	if !snap.Unlimited {
		out.AvailableAfterHalfDays = b.AvailableHalfDays - b.PendingHalfDays - halfDays
	}
	out.Refusal = a.Apply(leaveaccount.Application{Span: q.Span, HalfDays: halfDays}, snap, h.now())
	return out, nil
}
