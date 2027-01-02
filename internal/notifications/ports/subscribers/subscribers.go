// Package subscribers holds the Notifications module's inbound event consumers.
// Subscriber-decides (Udi Dahan): this module subscribes to OTHER modules'
// integration events and decides recipient + content; producers don't know
// about notifications. Cross-module by integration-event contract only.
//
// v1 wires the events that carry a DIRECT recipient membership (no identity /
// role lookup): CRM lead-assigned, Tasks work-item created + overdue, Orders
// order-confirmed. Role-fan-out categories (lead_converted to the management
// chain, work_item_overdue hierarchy, stock alerts) are forward-declared in the
// notification.Category catalogue and added as their recipient-resolution
// (identity hierarchy reads) lands.
package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/money"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// Handler names — CI-stable. DO NOT rename.
const (
	HandlerLeadAssigned    = "notifications.subscribers.LeadAssigned"
	HandlerWorkItemCreated = "notifications.subscribers.WorkItemCreated"
	HandlerWorkItemOverdue = "notifications.subscribers.WorkItemOverdue"
	HandlerOrderConfirmed  = "notifications.subscribers.OrderConfirmed"
)

// A re-delivered source event writes no second notice: a unique index holds one notice per recipient and source
// (ErrDuplicateNotice → success). A source that may tell the same thing again adds the event's id to the key.

// eventID is the id of the message the event arrived in: the same on every redelivery and replay.
func eventID(ctx context.Context) (string, error) {
	msg := cqrs.OriginalMessageFromCtx(ctx)
	if msg == nil || msg.UUID == "" {
		return "", errors.New("notifications: the event arrived without a message id")
	}
	return msg.UUID, nil
}

// midString maps a uuid to its string form, or "" for the nil uuid (so the
// optional created_by maps to NULL and a missing recipient is detectable).
func midString(u uuid.UUID) string {
	if u == uuid.Nil {
		return ""
	}
	return u.String()
}

// LeadAssignedSubscriber notifies the new assignee of a CRM lead.
type LeadAssignedSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewLeadAssignedSubscriber wires the subscriber. log is required.
func NewLeadAssignedSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *LeadAssignedSubscriber {
	if log == nil {
		panic("subscribers: NewLeadAssignedSubscriber log required")
	}
	return &LeadAssignedSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for crm.lead_assigned.v1.
func (h *LeadAssignedSubscriber) Handle(ctx context.Context, evt *crmevents.CrmLeadAssignedV1) error {
	recipient := midString(evt.AssigneeMembershipID)
	if recipient == "" {
		return nil // unassigned — nobody to notify
	}
	leadID := evt.LeadID.String()
	if evt.BatchID != uuid.Nil {
		if evt.Handover {
			// a leaver's hand-over tells its receiver once, with the count, from its own digest
			// (identity.member_handover_completed.v1, LVR-M9)
			return nil
		}
		// One notice per batch and recipient, never one per lead (ADR 0077): the batch is the source
		// entity, so the batch's other leads are duplicates.
		batch := evt.BatchID.String()
		_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tenancy.ID(evt.TenantID().String()),
			RecipientMembershipID: memberid.ID(recipient),
			Category:              notification.CategoryLeadAssigned,
			Title:                 "Leads were assigned to you",
			SourceModule:          "crm",
			SourceEntityType:      SourceLeadBatch,
			SourceEntityID:        batch,
			DeepLink:              "/leads?handover=" + batch,
			CreatedByMembershipID: memberid.ID(midString(evt.AssignedByMembershipID)),
		})
		if err != nil {
			return fmt.Errorf("notifications lead-assigned (batch): %w", err)
		}
		return nil
	}
	event, err := eventID(ctx)
	if err != nil {
		return err
	}
	_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
		SourceEventID:         event,
		TenantID:              tenancy.ID(evt.TenantID().String()),
		RecipientMembershipID: memberid.ID(recipient),
		Category:              notification.CategoryLeadAssigned,
		Title:                 "A new lead was assigned to you",
		SourceModule:          "crm",
		SourceEntityType:      SourceLead,
		SourceEntityID:        leadID,
		DeepLink:              "/crm/leads/" + leadID,
		CreatedByMembershipID: memberid.ID(midString(evt.AssignedByMembershipID)),
	})
	if err != nil {
		return fmt.Errorf("notifications lead-assigned: %w", err)
	}
	return nil
}

// WorkItemCreatedSubscriber notifies the assignee of a newly created task.
type WorkItemCreatedSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewWorkItemCreatedSubscriber wires the subscriber. log is required.
func NewWorkItemCreatedSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *WorkItemCreatedSubscriber {
	if log == nil {
		panic("subscribers: NewWorkItemCreatedSubscriber log required")
	}
	return &WorkItemCreatedSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for tasks.work_item_created.v1.
func (h *WorkItemCreatedSubscriber) Handle(ctx context.Context, evt *tasksevents.WorkItemCreatedV1) error {
	recipient := midString(evt.AssignedToMembershipID)
	if recipient == "" {
		return nil // unassigned task — nobody to notify yet
	}
	workItemID := evt.WorkItemID.String()
	title := "New task assigned to you"
	if evt.Title != "" {
		title = "New task: " + evt.Title
	}
	event, err := eventID(ctx)
	if err != nil {
		return err
	}
	_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
		SourceEventID:         event,
		TenantID:              tenancy.ID(evt.TenantID().String()),
		RecipientMembershipID: memberid.ID(recipient),
		Category:              notification.CategoryWorkItemAssigned,
		Title:                 title,
		SourceModule:          "tasks",
		SourceEntityType:      SourceWorkItem,
		SourceEntityID:        workItemID,
		DeepLink:              "/tasks/" + workItemID,
		CreatedByMembershipID: memberid.ID(midString(evt.AssignedByMembershipID)),
	})
	if err != nil {
		return fmt.Errorf("notifications work-item-created: %w", err)
	}
	return nil
}

// WorkItemOverdueSubscriber notifies the assignee that their task is overdue.
type WorkItemOverdueSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewWorkItemOverdueSubscriber wires the subscriber. log is required.
func NewWorkItemOverdueSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *WorkItemOverdueSubscriber {
	if log == nil {
		panic("subscribers: NewWorkItemOverdueSubscriber log required")
	}
	return &WorkItemOverdueSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for tasks.work_item_overdue.v1. Cron-sourced,
// so there is no human creator — created_by is left empty (NULL).
func (h *WorkItemOverdueSubscriber) Handle(ctx context.Context, evt *tasksevents.WorkItemOverdueV1) error {
	recipient := midString(evt.AssignedToMembershipID)
	if recipient == "" {
		return nil
	}
	workItemID := evt.WorkItemID.String()
	event, err := eventID(ctx)
	if err != nil {
		return err
	}
	_, err = h.create.Handle(ctx, command.CreateNotificationCommand{
		SourceEventID:         event,
		TenantID:              tenancy.ID(evt.TenantID().String()),
		RecipientMembershipID: memberid.ID(recipient),
		Category:              notification.CategoryWorkItemOverdue,
		Title:                 "A task assigned to you is overdue",
		SourceModule:          "tasks",
		SourceEntityType:      SourceWorkItem,
		SourceEntityID:        workItemID,
		DeepLink:              "/tasks/" + workItemID,
	})
	if err != nil {
		return fmt.Errorf("notifications work-item-overdue: %w", err)
	}
	return nil
}

// HandlerTargetSet is the CI-stable name of the target-set handler.
const HandlerTargetSet = "notifications.subscribers.TargetSet"

// TargetSetSubscriber tells a member their sales target for a month was set.
type TargetSetSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewTargetSetSubscriber wires the subscriber. log is required.
func NewTargetSetSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *TargetSetSubscriber {
	if log == nil {
		panic("subscribers: NewTargetSetSubscriber log required")
	}
	return &TargetSetSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for orders.target_plan_set.v1. Only a new money target
// says anything, and only to a member still with the company: a cleared target, a change of the
// product lines alone (the amount is the one they were told) and a leaver's corrected month say
// nothing. The notification names the month and the amount.
func (h *TargetSetSubscriber) Handle(ctx context.Context, evt *ordersevents.TargetPlanSetV1) error {
	if evt.MembershipID == "" || !evt.MemberActive || evt.ValuePaise == nil ||
		(evt.PreviousValuePaise != nil && *evt.PreviousValuePaise == *evt.ValuePaise) {
		return nil
	}
	_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(evt.TenantIDClaim.String()),
		RecipientMembershipID: memberid.ID(evt.MembershipID),
		Category:              notification.CategoryTargetSet,
		Title:                 TargetSetTitle(evt.Period, *evt.ValuePaise),
		SourceModule:          "orders",
		SourceEntityType:      SourceTargetPlan,
		SourceEntityID:        evt.PlanID + "@" + strconv.Itoa(evt.Version),
		DeepLink:              "/reports/targets/month",
		CreatedByMembershipID: memberid.ID(evt.ChangedByMembershipID),
	})
	if err != nil {
		return fmt.Errorf("notifications target-set: %w", err)
	}
	return nil
}

// TargetSetTitle is the line the member reads: "Your December 2026 target: ₹6,50,000.00", the
// month by name and the amount as every invoice writes rupees (money.FormatPaiseINR). A period
// that is not YYYY-MM is named as it came.
func TargetSetTitle(period string, paise int64) string {
	month := period
	if t, err := time.Parse(periodLayout, period); err == nil {
		month = t.UTC().Format(monthNameLayout)
	}
	return fmt.Sprintf("Your %s target: %s", month, money.FormatPaiseINR(paise))
}

// periodLayout is a target's month on the wire (YYYY-MM); monthNameLayout how a member reads it.
const (
	periodLayout    = "2006-01"
	monthNameLayout = "January 2006"
)

// OrderConfirmedSubscriber notifies the order confirmer that the order is set.
type OrderConfirmedSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewOrderConfirmedSubscriber wires the subscriber. log is required.
func NewOrderConfirmedSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *OrderConfirmedSubscriber {
	if log == nil {
		panic("subscribers: NewOrderConfirmedSubscriber log required")
	}
	return &OrderConfirmedSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for orders.order_confirmed.v1.
func (h *OrderConfirmedSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderConfirmedV1) error {
	recipient := evt.ConfirmedByMembershipID
	if recipient == "" {
		return nil
	}
	_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenancy.ID(evt.TenantIDClaim.String()),
		RecipientMembershipID: memberid.ID(recipient),
		Category:              notification.CategoryOrderConfirmed,
		Title:                 "Order confirmed",
		SourceModule:          "orders",
		SourceEntityType:      SourceOrder,
		SourceEntityID:        fmt.Sprintf("%s:%d", evt.OrderID, evt.ConfirmedAtUTC.Unix()), // one notice per confirm: a reconfirm after a send-back is a second one
		DeepLink:              "/orders/" + evt.OrderID,
		CreatedByMembershipID: memberid.ID(recipient),
	})
	if err != nil {
		return fmt.Errorf("notifications order-confirmed: %w", err)
	}
	return nil
}
