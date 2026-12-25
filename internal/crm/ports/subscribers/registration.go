package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-router-middleware  — wire-up file only; the cqrs handlers it builds are registered via messaging.Router.AddCqrsHandler, which attaches IdempotencyMiddleware to every handler, so dedup happens at the router layer before any Handle runs.

// Handlers returns the CRM in-module cqrs handlers. Each arg may be nil in
// test fixtures that opt out — nils are skipped.
//
// Post-cqrs (ADR 0067): the EventProcessor derives each handler's subscribe
// topic from the event alias (platform.lead_purchased.v1 → platform.events;
// crm.call_logged.v1 → crm.events), so this no longer takes topic strings. The
// composition root registers each handler via messaging.Router.AddCqrsHandler.
func Handlers(ingest *PurchasedLeadIngestor, callback *CallbackReminderCreator, custody *MembershipCustodySubscriber, handover ...*MemberHandoverSubscriber) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	for _, h := range handover {
		if h != nil {
			handlers = append(handlers, cqrs.NewEventHandler(HandlerMemberHandover, h.Handle),
				cqrs.NewEventHandler(HandlerMemberHandoverRetry, h.HandleRetry))
		}
	}
	if ingest != nil {
		// idempotent by the purchase id (a precheck and a unique index), and a lead that lands late is still the right lead: a
		// dead letter of the buyer's lead may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerIngestLeadPurchased, ingest.Handle)))
	}
	if callback != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerCreateCallbackReminder, callback.Handle))
	}
	if custody != nil {
		handlers = append(handlers,
			cqrs.NewEventHandler(HandlerMembershipLeftCustody, custody.HandleLeft),
			cqrs.NewEventHandler(HandlerMembershipReactivatedCustody, custody.HandleReactivated))
	}
	return handlers
}

// HeldRowsReleasedHandlers returns the cqrs handler of the cascade (imports.held_rows_released.v1 → the rows
// of CRM's customers kind retried). A nil subscriber is skipped.
func HeldRowsReleasedHandlers(sub *HeldRowsReleasedSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: a landed row is a key its lead carries, so the retry of it again writes nothing.
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerHeldRowsReleased, sub.Handle))}
}

// OwnerRelinkHandlers returns the cqrs handlers that give imported customers and leads to their owner once that
// member is in the company (lane OW). A nil subscriber registers none.
func OwnerRelinkHandlers(sub *OwnerRelinkSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: a claim clears the customer's wait with its owner, so a late delivery finds nothing
	// waiting, or claims a customer that waited all along, and a lost one leaves a customer unowned (the
	// "Complete your data" owner gap names it).
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkMembers, sub.HandleMembersRegistered)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkProfile, sub.HandleProfileUpdated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkReactivated, sub.HandleReactivated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkCustomers, sub.HandleCustomersImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkLeads, sub.HandleLeadsImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOwnerRelinkEmailChanged, sub.HandleEmailChanged)),
	}
}

// LeadProjectionHandlers returns the cqrs handlers that keep a lead's last-contacted and next-follow-up
// columns current. A nil subscriber registers none.
func LeadProjectionHandlers(sub *LeadProjectionSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: the last-contacted write only moves forward and the next follow-up is recomputed from
	// state, so a late or repeated delivery writes the same value.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadLastContacted, sub.HandleCallLogged)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadNextFollowUp, sub.HandleReminderCreated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadNextFollowUpSent, sub.HandleReminderMarkedSent)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadNextFollowUpCancelled, sub.HandleReminderCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadNextFollowUpReassigned, sub.HandleReminderReassigned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadNextFollowUpRescheduled, sub.HandleReminderRescheduled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadLastContactedImported, sub.HandleFollowUpsImported)),
	}
}

// LeadLostHandlers returns the cqrs handler that ends a lost lead's follow-ups. A nil subscriber registers none.
func LeadLostHandlers(sub *LeadLostSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: it cancels only what is still pending, so a late delivery finds nothing to do.
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadLostReminders, sub.Handle))}
}

// LeadDepthHandlers returns the cqrs handlers of contacts, licences, merge and undo. Nil subscribers register none.
func LeadDepthHandlers(sub *LeadDepthSubscriber, licences *ImportedLicencesSubscriber) []cqrs.EventHandler {
	if sub == nil || licences == nil {
		return nil
	}
	// Replay-safe: each changes only what is still pending or not yet recorded.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerImportedLicences, licences.Handle)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMergedLeadReminders, sub.HandleMerged)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerUndoneConversion, sub.HandleUndone)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerConversionUndoAccepted, sub.HandleAccountClosed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerConversionUndoRefused, sub.HandleAccountCloseRefused)),
	}
}

// DistributionHandlers returns the cqrs handlers of the distribution rules: a new lead is routed, a routed lead is assigned, and an
// assigned lead gets its first-call reminder. A nil subscriber registers none.
func DistributionHandlers(route *RouteRegisteredLeadsSubscriber, assign *AssignRoutedLeadSubscriber, firstCall *FirstCallReminderSubscriber) []cqrs.EventHandler {
	var out []cqrs.EventHandler
	if route != nil {
		// Replay-safe: a lead is decided once (its pick is recorded), so a late delivery finds it decided.
		out = append(out, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerRouteRegisteredLeads, route.Handle)))
	}
	if assign != nil {
		// Not replay-safe: a lead returned to the pool since must not be given again to the member an old decision named.
		out = append(out, cqrs.NewEventHandler(HandlerAssignRoutedLead, assign.Handle))
	}
	if firstCall != nil {
		// Replay-safe: the reminder's id comes from the assignment, so a late delivery meets its key.
		out = append(out, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerFirstCallReminder, firstCall.Handle)))
	}
	return out
}
