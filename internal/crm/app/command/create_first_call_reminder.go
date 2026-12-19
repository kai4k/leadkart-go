package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderCreator creates a reminder; [CreateReminderHandler] is the one that does.
type ReminderCreator interface {
	Handle(ctx context.Context, cmd CreateReminderCommand) (CreateReminderResult, error)
}

// PendingReminderChecker says whether a lead holds a pending reminder of any type.
type PendingReminderChecker interface {
	HasPendingForLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (bool, error)
}

// firstCallNamespace derives a first-call reminder's id from the assignment it follows, so a redelivery meets its primary key.
var firstCallNamespace = uuid.MustParse("8f4c6d52-3b0a-5e51-9b87-0c1f6a9f2d44") //nolint:gochecknoglobals // a constant namespace

// CreateFirstCallReminderCommand is an assignment of a lead: its fencing version and when it happened.
type CreateFirstCallReminderCommand struct {
	TenantID          tenant.ID
	LeadID            crmlead.ID
	Assignee          string
	AssignmentVersion int64
	AssignedAt        time.Time
}

// CreateFirstCallReminderHandler raises the reminder to call a lead within the company's first-call hours of its assignment (design
// call 23). Only when the company set the hours, the lead has never been called and holds no pending reminder of any type (one to-do per
// intent): a lead already being followed up needs no second one.
type CreateFirstCallReminderHandler struct {
	rules     distribution.Repository
	facts     RoutingFactsReader
	pending   PendingReminderChecker
	reminders ReminderCreator
	newID     func(lead crmlead.ID, assignmentVersion int64) reminder.ID
}

// NewCreateFirstCallReminderHandler wires the handler.
func NewCreateFirstCallReminderHandler(rules distribution.Repository, facts RoutingFactsReader, pending PendingReminderChecker, reminders ReminderCreator, newID func(lead crmlead.ID, assignmentVersion int64) reminder.ID) CreateFirstCallReminderHandler {
	if rules == nil || facts == nil || pending == nil || reminders == nil || newID == nil {
		panic("command: NewCreateFirstCallReminderHandler all dependencies required")
	}
	return CreateFirstCallReminderHandler{rules: rules, facts: facts, pending: pending, reminders: reminders, newID: newID}
}

// Handle raises the reminder, or nothing.
func (h CreateFirstCallReminderHandler) Handle(ctx context.Context, cmd CreateFirstCallReminderCommand) error {
	rules, err := h.rules.GetByTenant(ctx, cmd.TenantID)
	if errors.Is(err, distribution.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("first call reminder: rules: %w", err)
	}
	hours := rules.FirstCallHours()
	if hours == nil {
		return nil
	}
	rf, err := h.facts.RoutingFacts(ctx, cmd.TenantID, cmd.LeadID)
	if errors.Is(err, ErrLeadNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("first call reminder: lead: %w", err)
	}
	if rf.Called || rf.Lost {
		return nil
	}
	held, err := h.pending.HasPendingForLead(ctx, cmd.TenantID, cmd.LeadID)
	if err != nil {
		return fmt.Errorf("first call reminder: pending: %w", err)
	}
	if held {
		return nil
	}
	_, err = h.reminders.Handle(ctx, CreateReminderCommand{
		TenantID: cmd.TenantID, LeadID: cmd.LeadID, AssignedToMembershipID: cmd.Assignee, Type: reminder.TypeFirstCall,
		DueAt: cmd.AssignedAt.Add(time.Duration(*hours) * time.Hour), Notes: fmt.Sprintf("call this lead within %d hours of its assignment", *hours),
		ID: h.newID(cmd.LeadID, cmd.AssignmentVersion),
	})
	if errors.Is(err, ErrLeadTerminal) || errors.Is(err, ErrLeadNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("first call reminder: create: %w", err)
	}
	return nil
}

// FirstCallReminderID is the id of the first-call reminder that follows an assignment of a lead: derived from both, so a redelivery
// meets the reminder's primary key. The composition root hands it to the handler.
//
// arch-test:exported-for-wiring
func FirstCallReminderID(lead crmlead.ID, assignmentVersion int64) reminder.ID {
	return reminder.ID(uuid.NewSHA1(firstCallNamespace, fmt.Appendf(nil, "%s|%d", lead, assignmentVersion)).String())
}
