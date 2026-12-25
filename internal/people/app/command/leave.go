package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// HolidayLister lists the holidays dated from..to inclusive.
type HolidayLister interface {
	ListInRange(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*holiday.Holiday, error)
}

// Leave is what the leave request commands need.
type Leave struct {
	Accounts leaveaccount.Repository
	Types    leavetype.Repository
	Policies workdayRules
	Holidays HolidayLister
	Staff    attendance.Directory
	Now      func() time.Time
	NewID    func() string
	Offset   int // business-day offset, minutes
}

func (d Leave) check() Leave {
	if d.Accounts == nil || d.Types == nil || d.Policies == nil || d.Holidays == nil || d.Staff == nil || d.Now == nil || d.NewID == nil {
		panic("command: leave dependencies required")
	}
	return d
}

// ApplyLeaveCommand files a member's own request.
type ApplyLeaveCommand struct {
	TenantID tenancy.ID
	Member   string
	TypeID   leavetype.ID
	Span     leaveaccount.Span
	Reason   string
}

// ApplyLeaveHandler files leave requests.
type ApplyLeaveHandler struct{ d Leave }

// NewApplyLeaveHandler wires the handler.
func NewApplyLeaveHandler(d Leave) ApplyLeaveHandler { return ApplyLeaveHandler{d.check()} }

// Handle counts the working half days and files them on the account of their leave year.
func (h ApplyLeaveHandler) Handle(ctx context.Context, cmd ApplyLeaveCommand) (leaveaccount.RequestID, error) {
	id := leaveaccount.RequestID(h.d.NewID())
	t, err := h.d.Types.GetByID(ctx, cmd.TenantID, cmd.TypeID)
	if err != nil {
		return "", fmt.Errorf("apply leave: type: %w", err)
	}
	policy, err := h.d.Policies.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return "", fmt.Errorf("apply leave: policy: %w", err)
	}
	holidays, err := h.d.Holidays.ListInRange(ctx, cmd.TenantID, cmd.Span.From, cmd.Span.To)
	if err != nil {
		return "", fmt.Errorf("apply leave: holidays: %w", err)
	}
	year, halfDays, err := leaveaccount.Count(workdaypolicy.Calendar{Policy: policy.Settings(), Holidays: holiday.PublicNames(holidays)}, cmd.Span)
	if err != nil {
		return "", fmt.Errorf("apply leave: %w", err)
	}
	members, err := h.d.Staff.Members(ctx, cmd.TenantID)
	if err != nil {
		return "", fmt.Errorf("apply leave: members: %w", err)
	}
	var manager string
	if i := slices.IndexFunc(members, func(m attendance.Member) bool { return m.ID == cmd.Member }); i >= 0 {
		manager = members[i].ReportsTo
	}
	in := leaveaccount.Application{ID: id, Span: cmd.Span, HalfDays: halfDays, Reason: cmd.Reason, Manager: manager}
	err = h.d.Accounts.UpdateByKeys(ctx, cmd.TenantID, cmd.Member, year, leaveaccount.ID(h.d.NewID()), func(a *leaveaccount.Account) (bool, error) {
		return true, a.Apply(in, t.Snapshot(), h.d.Now())
	})
	if err != nil {
		return "", fmt.Errorf("apply leave: %w", err)
	}
	return id, nil
}

// DecideLeaveCommand approves, rejects or cancels a request.
type DecideLeaveCommand struct {
	TenantID tenancy.ID
	ID       leaveaccount.RequestID
	By       string
	Reason   string
	// Approver says By holds the approve reach over the requester; only cancel reads it.
	Approver bool
}

// onRequest locks the account holding the request and runs fn on it.
func (d Leave) onRequest(ctx context.Context, what string, cmd DecideLeaveCommand, fn func(*leaveaccount.Account) error) error {
	account, _, _, err := d.Accounts.GetRequestKeys(ctx, cmd.TenantID, cmd.ID)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	err = d.Accounts.UpdateByID(ctx, cmd.TenantID, account, func(a *leaveaccount.Account) (bool, error) {
		return true, fn(a)
	})
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// ApproveLeaveHandler approves requests.
type ApproveLeaveHandler struct{ d Leave }

// NewApproveLeaveHandler wires the handler.
func NewApproveLeaveHandler(d Leave) ApproveLeaveHandler { return ApproveLeaveHandler{d.check()} }

// Handle approves.
func (h ApproveLeaveHandler) Handle(ctx context.Context, cmd DecideLeaveCommand) error {
	// The type is read before the account is locked; a request never changes its type.
	_, member, year, err := h.d.Accounts.GetRequestKeys(ctx, cmd.TenantID, cmd.ID)
	if err != nil {
		return fmt.Errorf("approve leave: %w", err)
	}
	account, err := h.d.Accounts.GetByKeys(ctx, cmd.TenantID, member, year, "")
	if err != nil {
		return fmt.Errorf("approve leave: %w", err)
	}
	requests := account.Snapshot().Requests
	i := slices.IndexFunc(requests, func(r leaveaccount.Request) bool { return r.ID == cmd.ID })
	if i < 0 {
		return leaveaccount.ErrRequestNotFound
	}
	t, err := h.d.Types.GetByID(ctx, cmd.TenantID, requests[i].TypeID)
	if err != nil {
		return fmt.Errorf("approve leave: type: %w", err)
	}
	return h.d.onRequest(ctx, "approve leave", cmd, func(a *leaveaccount.Account) error {
		return a.Approve(cmd.ID, t.Snapshot(), cmd.By, h.d.Now())
	})
}

// RejectLeaveHandler rejects requests.
type RejectLeaveHandler struct{ d Leave }

// NewRejectLeaveHandler wires the handler.
func NewRejectLeaveHandler(d Leave) RejectLeaveHandler { return RejectLeaveHandler{d.check()} }

// Handle rejects.
func (h RejectLeaveHandler) Handle(ctx context.Context, cmd DecideLeaveCommand) error {
	return h.d.onRequest(ctx, "reject leave", cmd, func(a *leaveaccount.Account) error {
		return a.Reject(cmd.ID, cmd.By, cmd.Reason, h.d.Now())
	})
}

// CancelLeaveHandler cancels requests.
type CancelLeaveHandler struct{ d Leave }

// NewCancelLeaveHandler wires the handler.
func NewCancelLeaveHandler(d Leave) CancelLeaveHandler { return CancelLeaveHandler{d.check()} }

// Handle cancels.
func (h CancelLeaveHandler) Handle(ctx context.Context, cmd DecideLeaveCommand) error {
	return h.d.onRequest(ctx, "cancel leave", cmd, func(a *leaveaccount.Account) error {
		return a.Cancel(cmd.ID, leaveaccount.Canceller{
			By: cmd.By, Approver: cmd.Approver, Reason: cmd.Reason, Today: expiry.BusinessDay(h.d.Now(), h.d.Offset),
		}, h.d.Now())
	})
}

// AdjustLeaveCommand moves a balance by hand (people.configure).
type AdjustLeaveCommand struct {
	TenantID tenancy.ID
	Member   string
	TypeID   leavetype.ID
	Year     int
	HalfDays int
	Reason   string
	By       string
}

// AdjustLeaveHandler adjusts balances.
type AdjustLeaveHandler struct{ d Leave }

// NewAdjustLeaveHandler wires the handler.
func NewAdjustLeaveHandler(d Leave) AdjustLeaveHandler { return AdjustLeaveHandler{d.check()} }

// Handle appends the adjustment.
func (h AdjustLeaveHandler) Handle(ctx context.Context, cmd AdjustLeaveCommand) error {
	if _, err := h.d.Types.GetByID(ctx, cmd.TenantID, cmd.TypeID); err != nil {
		return fmt.Errorf("adjust leave: type: %w", err)
	}
	err := h.d.Accounts.UpdateByKeys(ctx, cmd.TenantID, cmd.Member, cmd.Year, leaveaccount.ID(h.d.NewID()), func(a *leaveaccount.Account) (bool, error) {
		return true, a.Adjust(leaveaccount.EntryID(h.d.NewID()), cmd.TypeID, cmd.HalfDays, cmd.Reason, cmd.By, h.d.Now())
	})
	if err != nil {
		return fmt.Errorf("adjust leave: %w", err)
	}
	return nil
}
