package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// A due notice's source id carries its due time, so a rescheduled reminder is a new notice.

// Handler names for the CRM follow-up notices — CI-stable. DO NOT rename.
const (
	HandlerReminderDue   = "notifications.subscribers.ReminderDue"
	HandlerLeadConverted = "notifications.subscribers.LeadConverted"
)

// dueTimeLayout writes a due time in the notice body ("18 Dec, 15:00"), in the company's own time.
const dueTimeLayout = "2 Jan, 15:04"

// followUpLabel names the kind of follow-up in the notice; an event without a kind reads as a plain follow-up.
func followUpLabel(kind string) string {
	switch kind {
	case "callback":
		return "Callback"
	case "mature_lead":
		return "Reorder follow-up"
	default:
		return "Follow-up"
	}
}

// localDue writes the due time at the company's offset, with the offset named ("18 Dec, 15:00 (UTC+05:30)").
func localDue(t time.Time, offsetMinutes int) string {
	sign, abs := "+", offsetMinutes
	if abs < 0 {
		sign, abs = "-", -abs
	}
	zone := time.FixedZone("", offsetMinutes*60)
	return fmt.Sprintf("%s (UTC%s%02d:%02d)", t.In(zone).Format(dueTimeLayout), sign, abs/60, abs%60)
}

// ReminderDueSubscriber tells the person a follow-up is due: the member the reminder reminds, or the stand-in while
// they have left (crm.reminder_due.v1). A reorder follow-up also tells their manager, and for a customer nobody
// holds, the members who distribute leads. A person who left, or an inactive member, is told nothing.
type ReminderDueSubscriber struct {
	create  command.CreateNotificationHandler
	members command.ActiveMemberChecker
	reorder command.ReorderRecipientResolver
	clock   command.CompanyOffsetReader
	log     *slog.Logger
}

// NewReminderDueSubscriber wires the subscriber. members, reorder, clock and log are required.
func NewReminderDueSubscriber(create command.CreateNotificationHandler, members command.ActiveMemberChecker, reorder command.ReorderRecipientResolver, clock command.CompanyOffsetReader, log *slog.Logger) *ReminderDueSubscriber {
	if members == nil || reorder == nil || clock == nil || log == nil {
		panic("subscribers: NewReminderDueSubscriber members, reorder, clock and log required")
	}
	return &ReminderDueSubscriber{create: create, members: members, reorder: reorder, clock: clock, log: log}
}

// Handle is the typed cqrs handler for crm.reminder_due.v1. The source id opens with the lead (the notice opens
// the lead's page) and ends with the reminder and its due time: one notice per reminder per due time.
func (h *ReminderDueSubscriber) Handle(ctx context.Context, evt *crmevents.CrmReminderDueV1) error {
	tid := tenancy.ID(evt.TenantIDClaim.String())
	lead := evt.LeadID.String()
	recipients, err := h.recipients(ctx, tid, lead, evt)
	if err != nil {
		return fmt.Errorf("notifications reminder-due: recipients: %w", err)
	}
	for _, recipient := range recipients {
		active, err := h.members.IsActive(ctx, tid, recipient)
		if err != nil {
			return fmt.Errorf("notifications reminder-due: member: %w", err)
		}
		if !active {
			h.log.DebugContext(ctx, "notifications: a due reminder is blocked, the recipient is inactive or left", "tenant_id", tid.String(), "reminder_id", evt.ReminderID.String())
			continue
		}
		offset, err := h.clock.OffsetMinutes(ctx, tid)
		if err != nil {
			return fmt.Errorf("notifications reminder-due: company time: %w", err)
		}
		_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tid,
			RecipientMembershipID: recipient,
			Category:              notification.CategoryReminder,
			Title:                 "A follow-up is due",
			Body:                  followUpLabel(evt.Type) + " due " + localDue(evt.DueAt, offset) + ".",
			SourceModule:          "crm",
			SourceEntityType:      SourceReminder,
			SourceEntityID:        fmt.Sprintf("%s:%s:%d", lead, evt.ReminderID, evt.DueAt.Unix()),
			DeepLink:              "/crm/leads/" + lead,
		})
		if err != nil {
			return fmt.Errorf("notifications reminder-due: %w", err)
		}
	}
	return nil
}

func (h *ReminderDueSubscriber) recipients(ctx context.Context, tid tenancy.ID, lead string, evt *crmevents.CrmReminderDueV1) ([]memberid.ID, error) {
	var standIn memberid.ID
	if evt.Responsible != uuid.Nil {
		standIn = memberid.ID(midString(evt.Responsible))
	}
	assignee := memberid.ID(midString(evt.AssignedTo))
	if evt.Type == "mature_lead" {
		return h.reorder.ReorderRecipients(ctx, tid, lead, assignee, standIn)
	}
	if standIn != "" {
		return []memberid.ID{standIn}, nil
	}
	return []memberid.ID{assignee}, nil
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
	tid := tenancy.ID(evt.TenantIDClaim.String())
	lead := evt.LeadID.String()
	people, err := h.recipients.LeadConvertedRecipients(ctx, tid, lead, memberid.ID(midString(evt.ConvertedByMembershipID)))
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
			CreatedByMembershipID: memberid.ID(midString(evt.ConvertedByMembershipID)),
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
