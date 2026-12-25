package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
)

// RequestCorrectionCommand asks for one day's times. A Member other than the Actor is a manager's
// mark, which the port has already authorised.
type RequestCorrectionCommand struct {
	TenantID       tenancy.ID
	Actor, Member  string
	Date           time.Time
	StartAt, EndAt time.Time
	Reason         string
}

// Corrections is what the correction handlers work over.
type Corrections struct {
	Repo     correction.Repository
	Days     attendance.Repository
	Policies workdayRules
	Staff    attendance.Directory
	Tx       pg.TenantUnitOfWork
	Now      func() time.Time
	NewID    func() correction.ID
	NewDayID func() attendance.ID
	Offset   int
}

func (c Corrections) check() {
	if c.Repo == nil || c.Days == nil || c.Policies == nil || c.Staff == nil || c.Tx == nil || c.Now == nil || c.NewID == nil || c.NewDayID == nil {
		panic("command: correction dependencies required")
	}
}

// RequestCorrectionHandler files a correction, or marks another member's day.
type RequestCorrectionHandler struct{ c Corrections }

// NewRequestCorrectionHandler wires the handler.
func NewRequestCorrectionHandler(c Corrections) RequestCorrectionHandler {
	c.check()
	return RequestCorrectionHandler{c: c}
}

// Handle stores the correction and answers its id.
func (h RequestCorrectionHandler) Handle(ctx context.Context, cmd RequestCorrectionCommand) (correction.ID, error) {
	draft := correction.Draft{
		ID: h.c.NewID(), TenantID: cmd.TenantID, Member: cmd.Member, BusinessDate: cmd.Date,
		StartAt: cmd.StartAt, EndAt: cmd.EndAt, Reason: cmd.Reason,
	}
	if cmd.Actor != cmd.Member {
		return draft.ID, h.mark(ctx, draft, cmd.Actor)
	}
	manager, err := managerOf(ctx, h.c.Staff, cmd.TenantID, cmd.Member)
	if err != nil {
		return "", fmt.Errorf("request correction: %w", err)
	}
	req, err := correction.NewRequest(draft, manager, h.c.Now(), h.c.Offset)
	if err != nil {
		return "", fmt.Errorf("request correction: %w", err)
	}
	// Refused now rather than at approval: times the day could not take.
	if err := h.c.tryOnDay(ctx, req.Snapshot()); err != nil {
		return "", fmt.Errorf("request correction: %w", err)
	}
	if err := h.c.Repo.Add(ctx, req); err != nil {
		return "", fmt.Errorf("request correction: %w", err)
	}
	return draft.ID, nil
}

func (h RequestCorrectionHandler) mark(ctx context.Context, draft correction.Draft, by string) error {
	m, err := correction.NewMark(draft, by, h.c.Now(), h.c.Offset)
	if err != nil {
		return fmt.Errorf("mark day: %w", err)
	}
	err = h.c.Tx.WithinTenantTx(ctx, draft.TenantID, func(ctx context.Context) error {
		if err := h.c.Repo.Add(ctx, m); err != nil {
			return err
		}
		return h.c.applyToDay(ctx, m.Snapshot())
	})
	if err != nil {
		return fmt.Errorf("mark day: %w", err)
	}
	return nil
}

// managerOf is who the member reports to, empty when nobody.
func managerOf(ctx context.Context, staff attendance.Directory, tenantID tenancy.ID, member string) (string, error) {
	members, err := staff.Members(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("members: %w", err)
	}
	i := slices.IndexFunc(members, func(m attendance.Member) bool { return m.ID == member })
	if i < 0 {
		return "", nil
	}
	return members[i].ReportsTo, nil
}

// dayFor answers the member's stored day of the date, or an empty one.
func (c Corrections) dayFor(ctx context.Context, s correction.Snapshot) (d *attendance.Day, stored bool, err error) {
	d, err = c.Days.GetByMemberDate(ctx, s.TenantID, s.Member, s.BusinessDate)
	if errors.Is(err, attendance.ErrNotFound) {
		return attendance.UnmarshalFromDB(attendance.Snapshot{
			ID: c.NewDayID(), TenantID: s.TenantID, Member: s.Member, BusinessDate: s.BusinessDate,
		}), false, nil
	}
	return d, err == nil, err
}

// tryOnDay applies the times to a copy that is thrown away.
func (c Corrections) tryOnDay(ctx context.Context, s correction.Snapshot) error {
	rules, err := c.Policies.GetByID(ctx, s.TenantID)
	if err != nil {
		return err
	}
	d, _, err := c.dayFor(ctx, s)
	if err != nil {
		return err
	}
	return d.Correct(s.StartAt, s.EndAt, rules.Settings(), c.Offset)
}

// applyToDay writes approved times to the member's day, creating it when there was none.
func (c Corrections) applyToDay(ctx context.Context, s correction.Snapshot) error {
	rules, err := c.Policies.GetByID(ctx, s.TenantID)
	if err != nil {
		return err
	}
	d, stored, err := c.dayFor(ctx, s)
	if err != nil {
		return err
	}
	if !stored {
		if err := d.Correct(s.StartAt, s.EndAt, rules.Settings(), c.Offset); err != nil {
			return err
		}
		return c.Days.Add(ctx, d)
	}
	return c.Days.UpdateByID(ctx, s.TenantID, d.Snapshot().ID, func(d *attendance.Day) (bool, error) {
		return true, d.Correct(s.StartAt, s.EndAt, rules.Settings(), c.Offset)
	})
}

// DecideCorrectionCommand approves, rejects or cancels one correction.
type DecideCorrectionCommand struct {
	TenantID tenancy.ID
	ID       correction.ID
	By       string
	Reason   string // rejection only
}

// ApproveCorrectionHandler approves and applies.
type ApproveCorrectionHandler struct{ c Corrections }

// NewApproveCorrectionHandler wires the handler.
func NewApproveCorrectionHandler(c Corrections) ApproveCorrectionHandler {
	c.check()
	return ApproveCorrectionHandler{c: c}
}

// Handle moves the correction and the day together.
func (h ApproveCorrectionHandler) Handle(ctx context.Context, cmd DecideCorrectionCommand) error {
	err := h.c.Tx.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		var approved correction.Snapshot
		err := h.c.Repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *correction.Correction) (bool, error) {
			err := x.Approve(cmd.By, h.c.Now())
			approved = x.Snapshot()
			return true, err
		})
		if err != nil {
			return err
		}
		return h.c.applyToDay(ctx, approved)
	})
	if err != nil {
		return fmt.Errorf("approve correction: %w", err)
	}
	return nil
}

// RejectCorrectionHandler refuses a correction.
type RejectCorrectionHandler struct {
	repo correction.Repository
	now  func() time.Time
}

// NewRejectCorrectionHandler wires the handler.
func NewRejectCorrectionHandler(repo correction.Repository, now func() time.Time) RejectCorrectionHandler {
	if repo == nil || now == nil {
		panic("command: NewRejectCorrectionHandler dependencies required")
	}
	return RejectCorrectionHandler{repo: repo, now: now}
}

// Handle records the refusal.
func (h RejectCorrectionHandler) Handle(ctx context.Context, cmd DecideCorrectionCommand) error {
	err := h.repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *correction.Correction) (bool, error) {
		return true, x.Reject(cmd.By, cmd.Reason, h.now())
	})
	if err != nil {
		return fmt.Errorf("reject correction: %w", err)
	}
	return nil
}

// CancelCorrectionHandler withdraws a pending correction.
type CancelCorrectionHandler struct {
	repo correction.Repository
	now  func() time.Time
}

// NewCancelCorrectionHandler wires the handler.
func NewCancelCorrectionHandler(repo correction.Repository, now func() time.Time) CancelCorrectionHandler {
	if repo == nil || now == nil {
		panic("command: NewCancelCorrectionHandler dependencies required")
	}
	return CancelCorrectionHandler{repo: repo, now: now}
}

// Handle cancels.
func (h CancelCorrectionHandler) Handle(ctx context.Context, cmd DecideCorrectionCommand) error {
	err := h.repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *correction.Correction) (bool, error) {
		return true, x.Cancel(cmd.By, h.now())
	})
	if err != nil {
		return fmt.Errorf("cancel correction: %w", err)
	}
	return nil
}
