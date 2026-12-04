package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-dedup-window — every handler routes through
// CreateNotification → repository.Add, whose time-windowed dedup probe
// suppresses a re-delivered source event (ErrDuplicateInDedupWindow → success);
// the router IdempotencyMiddleware is the primary dedup.

// Handlers returns the Notifications in-module cqrs handlers — all cross-module
// consumers (subscriber-decides fan-out). Each arg may be nil in test fixtures
// that opt out; nils are skipped.
//
// Post-cqrs (ADR 0067): the EventProcessor derives each handler's subscribe
// topic from the event alias (crm.lead_assigned.v1 → crm.events, etc.), so this
// takes no topic strings.
func Handlers(
	leadAssigned *LeadAssignedSubscriber,
	workItemCreated *WorkItemCreatedSubscriber,
	workItemOverdue *WorkItemOverdueSubscriber,
	orderConfirmed *OrderConfirmedSubscriber,
	stockAlerts *StockAlertSubscriber,
	memberHandover *MemberHandoverSubscriber,
	targetSet *TargetSetSubscriber,
	approvals *ApprovalSubscriber,
	emailChange *EmailChangeSubscriber,
) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if emailChange != nil {
		// Replay-safe: each notice says a change or a refusal that does not un-happen; the dedup
		// window keeps a double delivery to one row.
		handlers = append(handlers,
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerEmailChanged, emailChange.HandleEmailChanged)),
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerEmailChangeDenied, emailChange.HandleDenied)),
			// Not replay-safe: "a request waits for you" is a claim about now. A late one for a
			// request decided since would send an approver to nothing to do.
			cqrs.NewEventHandler(HandlerEmailChangeRequested, emailChange.HandleRequested),
			// Not replay-safe, for the same reason: a request that became staff's (RR2-M5).
			cqrs.NewEventHandler(HandlerEmailChangeRerouted, emailChange.HandleRerouted))
	}
	if memberHandover != nil {
		// Replay-safe like the others: a digest says a handover finished, which does not un-happen.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMemberHandover, memberHandover.Handle)))
	}
	if targetSet != nil {
		// Replay-safe: one inbox line saying a target was set; the dedup window keeps a double
		// delivery to one row.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerTargetSet, targetSet.Handle)))
	}
	if leadAssigned != nil {
		// Replay-safe (also the next two and order-confirmed): the handler only writes one
		// inbox notification saying something happened, and the happening does not
		// un-happen. A late "lead assigned" or "order confirmed" is still true, and the
		// notification's dedup window keeps a double delivery to one row.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadAssigned, leadAssigned.Handle)))
	}
	if workItemCreated != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerWorkItemCreated, workItemCreated.Handle)))
	}
	if workItemOverdue != nil {
		// Not replay-safe: "overdue" is a claim about now. A late one for a task done
		// since would tell the assignee something false; the daily scan raises it again.
		handlers = append(handlers, cqrs.NewEventHandler(HandlerWorkItemOverdue, workItemOverdue.Handle))
	}
	if orderConfirmed != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderConfirmed, orderConfirmed.Handle)))
	}
	if stockAlerts != nil {
		handlers = append(handlers, StockAlertHandlers(stockAlerts)...)
	}
	if approvals != nil {
		handlers = append(handlers, ApprovalHandlers(approvals)...)
	}
	return handlers
}

// StockAlertHandlers registers the three Inventory stock alerts (expiring soon,
// expired on hand, below reorder level).
func StockAlertHandlers(s *StockAlertSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerBatchExpiringSoon, s.HandleExpiring),
		cqrs.NewEventHandler(HandlerBatchExpiredOnHand, s.HandleExpiredOnHand),
		cqrs.NewEventHandler(HandlerBelowReorder, s.HandleBelowReorder),
	}
}
