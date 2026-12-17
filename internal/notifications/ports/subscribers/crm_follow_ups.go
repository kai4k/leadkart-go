package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// arch-test:idempotency-via-dedup-window — every notice routes through CreateNotification → repository.Add, whose
// dedup probe suppresses a re-delivered event; the router's IdempotencyMiddleware (by message id, durable) is the
// primary dedup. A due notice's source id carries its due time, so a rescheduled reminder is a new notice.

// Handler names for the CRM follow-up notices — CI-stable. DO NOT rename.
const (
	HandlerReminderDue   = "notifications.subscribers.ReminderDue"
	HandlerLeadConverted = "notifications.subscribers.LeadConverted"
)

// dueTimeLayout writes a due time in the notice body ("18 Dec, 09:30").
const dueTimeLayout = "2 Jan, 15:04"

// ReminderDueSubscriber tells the person a follow-up is due: the member the reminder reminds, or the stand-in while
// they have left (crm.reminder_due.v1). A person who left, or an inactive member, is told nothing.
type ReminderDueSubscriber struct {
	create  command.CreateNotificationHandler
	members command.ActiveMemberChecker
	log     *slog.Logger
}

// NewReminderDueSubscriber wires the subscriber. members and log are required.
func NewReminderDueSubscriber(create command.CreateNotificationHandler, members command.ActiveMemberChecker, log *slog.Logger) *ReminderDueSubscriber {
	if members == nil || log == nil {
		panic("subscribers: NewReminderDueSubscriber members and log required")
	}
	return &ReminderDueSubscriber{create: create, members: members, log: log}
}

// Handle is the typed cqrs handler for crm.reminder_due.v1. The source id opens with the lead (the notice opens
// the lead's page) and ends with the reminder and its due time: one notice per reminder per due time.
func (h *ReminderDueSubscriber) Handle(ctx context.Context, evt *crmevents.CrmReminderDueV1) error {
	recipient := midString(evt.AssignedTo)
	if evt.Responsible != uuid.Nil {
		recipient = midString(evt.Responsible)
	}
	tid := tenant.ID(evt.TenantIDClaim.String())
	active, err := h.members.IsActive(ctx, tid, membership.ID(recipient))
	if err != nil {
		return fmt.Errorf("notifications reminder-due: member: %w", err)
	}
	if !active {
		h.log.DebugContext(ctx, "notifications: a due reminder is blocked, the recipient is inactive or left", "tenant_id", tid.String(), "reminder_id", evt.ReminderID.String())
		return nil
	}
	lead := evt.LeadID.String()
	_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tid,
		RecipientMembershipID: membership.ID(recipient),
		Category:              notification.CategoryReminder,
		Title:                 "A follow-up is due",
		Body:                  "Call back " + evt.DueAt.UTC().Format(dueTimeLayout) + " UTC.",
		SourceModule:          "crm",
		SourceEntityType:      SourceReminder,
		SourceEntityID:        fmt.Sprintf("%s:%s:%d", lead, evt.ReminderID, evt.DueAt.Unix()),
		DeepLink:              "/crm/leads/" + lead,
	})
	if err != nil {
		return fmt.Errorf("notifications reminder-due: %w", err)
	}
	return nil
}

// LeadConvertedSubscriber tells the lead's owner and the owner's manager that it converted (crm.lead_converted.v1).
type LeadConvertedSubscriber struct {
	create     command.CreateNotificationHandler
	recipients command.LeadConvertedRecipientResolver
	log        *slog.Logger
}

// NewLeadConvertedSubscriber wires the subscriber. recipients and log are required.
func NewLeadConvertedSubscriber(create command.CreateNotificationHandler, recipients command.LeadConvertedRecipientResolver, log *slog.Logger) *LeadConvertedSubscriber {
	if recipients == nil || log == nil {
		panic("subscribers: NewLeadConvertedSubscriber recipients and log required")
	}
	return &LeadConvertedSubscriber{create: create, recipients: recipients, log: log}
}

// Handle is the typed cqrs handler for crm.lead_converted.v1. A lead nobody owns tells nobody (retrying cannot make
// an owner appear).
func (h *LeadConvertedSubscriber) Handle(ctx context.Context, evt *crmevents.CrmLeadConvertedV1) error {
	tid := tenant.ID(evt.TenantIDClaim.String())
	lead := evt.LeadID.String()
	people, err := h.recipients.LeadConvertedRecipients(ctx, tid, lead, membership.ID(midString(evt.ConvertedByMembershipID)))
	if err != nil {
		return fmt.Errorf("notifications lead-converted: recipients: %w", err)
	}
	for _, m := range people {
		_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tid,
			RecipientMembershipID: m,
			Category:              notification.CategoryLeadConverted,
			Title:                 "A lead converted to a customer",
			SourceModule:          "crm",
			SourceEntityType:      SourceLead,
			SourceEntityID:        lead,
			DeepLink:              "/crm/leads/" + lead,
			CreatedByMembershipID: membership.ID(midString(evt.ConvertedByMembershipID)),
		})
		if err != nil {
			return fmt.Errorf("notifications lead-converted: %w", err)
		}
	}
	return nil
}

// CrmFollowUpHandlers registers the follow-up notices. "A follow-up is due" is a claim about now (a late one for a
// reminder cancelled since would be false; the reminder's own scan raised it once), so it is not replay-safe; a
// conversion does not un-happen.
func CrmFollowUpHandlers(due *ReminderDueSubscriber, converted *LeadConvertedSubscriber) []cqrs.EventHandler {
	var out []cqrs.EventHandler
	if due != nil {
		out = append(out, cqrs.NewEventHandler(HandlerReminderDue, due.Handle))
	}
	if converted != nil {
		out = append(out, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadConverted, converted.Handle)))
	}
	return out
}
