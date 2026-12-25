package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// MergedLeadLister names the leads already merged into a lead, so a second merge can point them at the new survivor.
type MergedLeadLister interface {
	ListMergedInto(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) ([]crmlead.ID, error)
}

// maxMergedPerLead bounds the duplicates one lead may absorb: its history reads them and the lead itself.
const maxMergedPerLead = audit.MaxRecordIDs - 1

// ErrTooManyMerged refuses a merge that would take a lead past maxMergedPerLead duplicates.
var ErrTooManyMerged = errs.New(errs.KindConflict, "crm_lead", "this lead already holds too many merged duplicates")

// MergeLeadsCommand merges Loser into Ref's lead, which survives.
type MergeLeadsCommand struct {
	Ref   LeadRef
	Loser crmlead.ID
	By    string
}

// MergeLeadsHandler marks a duplicate lead merged into another. The loser is kept, never deleted.
type MergeLeadsHandler struct {
	leads  crmlead.Repository
	merged MergedLeadLister
	uow    pg.UnitOfWork
	now    func() time.Time
}

// NewMergeLeadsHandler wires the handler.
func NewMergeLeadsHandler(leads crmlead.Repository, merged MergedLeadLister, uow pg.UnitOfWork, now func() time.Time) MergeLeadsHandler {
	if leads == nil || merged == nil || uow == nil || now == nil {
		panic("command: NewMergeLeadsHandler needs leads, merged, uow and now")
	}
	return MergeLeadsHandler{leads: leads, merged: merged, uow: uow, now: now}
}

// Handle merges in one transaction. Both leads must be visible to the caller.
func (h MergeLeadsHandler) Handle(ctx context.Context, cmd MergeLeadsCommand) error {
	t, winner := cmd.Ref.TenantID, cmd.Ref.LeadID
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		update := func(id crmlead.ID, fn func(*crmlead.CrmLead) (bool, error)) error {
			err := h.leads.UpdateByID(ctx, t, id, func(l *crmlead.CrmLead) (bool, error) {
				if !leadInScope(l, cmd.Ref.OnlyAssignedTo) {
					return false, ErrLeadNotFound
				}
				return fn(l)
			})
			if errors.Is(err, crmlead.ErrNotFound) {
				return ErrLeadNotFound
			}
			return err
		}
		// the survivor first: its row lock holds it unmerged while the loser is marked
		if err := update(winner, func(l *crmlead.CrmLead) (bool, error) {
			if l.Stage() == crmlead.StageMerged {
				return false, crmlead.ErrMerged
			}
			return false, nil
		}); err != nil {
			return err
		}
		earlier, err := h.merged.ListMergedInto(ctx, t, cmd.Loser)
		if err != nil {
			return fmt.Errorf("crm merge: list merged: %w", err)
		}
		already, err := h.merged.ListMergedInto(ctx, t, winner)
		if err != nil {
			return fmt.Errorf("crm merge: list merged: %w", err)
		}
		if len(already)+len(earlier)+1 > maxMergedPerLead {
			return ErrTooManyMerged
		}
		if err := update(cmd.Loser, func(l *crmlead.CrmLead) (bool, error) {
			err := l.MergeInto(winner, cmd.By, h.now())
			return err == nil, err
		}); err != nil {
			return err
		}
		for _, id := range earlier {
			if err := h.leads.UpdateByID(ctx, t, id, func(l *crmlead.CrmLead) (bool, error) { return l.Repoint(winner), nil }); err != nil {
				return fmt.Errorf("crm merge: repoint %s: %w", id, err)
			}
		}
		return nil
	})
}

// Reasons recorded on the reminders a merge or an undone conversion changes.
const (
	MergedReminderReason   = "The lead was merged into another lead."
	UndoneConversionReason = "The conversion was undone."
)

// LeadFollowUps moves or ends a lead's pending reminders after a merge or an undone conversion.
type LeadFollowUps struct {
	leads     crmlead.Repository
	reminders reminder.Repository
	now       func() time.Time
}

// NewLeadFollowUps wires the handler.
func NewLeadFollowUps(leads crmlead.Repository, reminders reminder.Repository, now func() time.Time) LeadFollowUps {
	if leads == nil || reminders == nil || now == nil {
		panic("command: NewLeadFollowUps needs leads, reminders and now")
	}
	return LeadFollowUps{leads: leads, reminders: reminders, now: now}
}

// MoveMerged moves the loser's pending reminders to the winner and its owner. A mature-lead reminder is cancelled
// (one may be pending per lead), and so is everything when the winner is lost. Safe to run twice.
func (h LeadFollowUps) MoveMerged(ctx context.Context, tenantID tenancy.ID, winner, loser crmlead.ID, by string) error {
	lead, err := h.leads.GetByID(ctx, tenantID, winner)
	if err != nil {
		return fmt.Errorf("crm move reminders: read lead: %w", err)
	}
	return h.eachPending(ctx, tenantID, loser, func(r *reminder.Reminder) (bool, error) {
		if r.Type() == reminder.TypeMatureLead || lead.Stage() == crmlead.StageLost {
			err := r.Cancel(by, MergedReminderReason, h.now())
			return err == nil, err
		}
		err := r.MoveToLead(winner, lead.AssigneeMembershipID(), by, MergedReminderReason, h.now())
		return err == nil, err
	})
}

// CancelMature cancels the pending mature-customer reminder of a lead that is a customer no longer.
func (h LeadFollowUps) CancelMature(ctx context.Context, tenantID tenancy.ID, lead crmlead.ID, by string) error {
	return h.eachPending(ctx, tenantID, lead, func(r *reminder.Reminder) (bool, error) {
		if r.Type() != reminder.TypeMatureLead {
			return false, nil
		}
		err := r.Cancel(by, UndoneConversionReason, h.now())
		return err == nil, err
	})
}

func (h LeadFollowUps) eachPending(ctx context.Context, tenantID tenancy.ID, lead crmlead.ID, change func(*reminder.Reminder) (bool, error)) error {
	page, err := h.reminders.ListPagePending(ctx, tenantID, reminder.PendingFilter{LeadID: lead}, pagination.Cursor{}, pagination.MaxPageSize)
	if err != nil {
		return fmt.Errorf("crm follow-ups: list: %w", err)
	}
	changed := 0
	for _, r := range page.Items {
		err := h.reminders.UpdateByID(ctx, tenantID, r.ID(), func(r *reminder.Reminder) (bool, error) {
			ok, err := change(r)
			if ok {
				changed++
			}
			return ok, err
		})
		if err != nil && !errors.Is(err, reminder.ErrConflict) && !errors.Is(err, reminder.ErrNotFound) {
			return fmt.Errorf("crm follow-ups: change %s: %w", r.ID(), err)
		}
	}
	if page.HasMore && changed > 0 {
		return fmt.Errorf("crm follow-ups: lead %s has more pending reminders than one page: run again", lead)
	}
	return nil
}
