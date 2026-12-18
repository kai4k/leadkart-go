package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
)

// arch-test:idempotency-via-router-middleware — wire-up file only; the cqrs
// handlers it builds are registered via messaging.Router.AddCqrsHandler, which
// attaches IdempotencyMiddleware to every handler, so dedup happens at the
// router layer before any Handle runs.

// Handlers returns the Tasks in-module cqrs handlers. Each arg may be nil in
// test fixtures that opt out — nils are skipped.
//
// The composition root registers each handler via messaging.Router.AddCqrsHandler (the EventProcessor derives the
// subscribe topic from the event alias, ADR 0067). CRM reminders own a lead's follow-ups (D3), so Tasks no longer
// consumes call_logged or lead_converted.
func Handlers(leadAssigned *LeadAssignedSubscriber, handover ...*MemberHandoverSubscriber) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	for _, h := range handover {
		if h != nil {
			handlers = append(handlers, cqrs.NewEventHandler(HandlerMemberHandover, h.Handle),
				cqrs.NewEventHandler(HandlerMemberHandoverRetry, h.HandleRetry))
		}
	}
	if leadAssigned != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerLeadAssigned, leadAssigned.Handle))
	}
	return handlers
}
