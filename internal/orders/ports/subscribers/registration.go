package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// Idempotent by router-middleware: the cqrs handlers built here are
// registered via messaging.Router.AddCqrsHandler, which attaches
// IdempotencyMiddleware to every handler; per-handler idempotency strategy is
// documented at each subscriber.

// Handlers returns the Orders in-module cqrs handlers. Each arg may be nil in
// test fixtures that opt out — nils are skipped.
//
// Post-cqrs (ADR 0067): the EventProcessor derives each handler's subscribe
// topic from the event alias (orders.order_packed.v1 → orders.events;
// dispatch.consignment_note_created.v1 → dispatch.events; etc.), so this takes
// no topic strings. autoInvoice consumes the module's own OrderPackedV1; the
// two consignment subscribers are cross-module consumers of dispatch.events;
// policyChanged is the cross-module consumer of companysettings.events that
// keeps the replica of the company commerce policy current (ADR 0070); heldRowsReleased consumes
// imports.held_rows_released.v1 and retries the rows of Orders' import kinds (the cascade).
func Handlers(
	autoInvoice *AutoInvoiceSubscriber,
	consignmentCreated *ConsignmentCreatedSubscriber,
	consignmentDelivered *ConsignmentDeliveredSubscriber,
	deliveryCorrected *ConsignmentDeliveryCorrectedSubscriber,
	cancelCompensation *CancelCompensationSubscriber,
	policyChanged *PolicyChangedSubscriber,
	heldRowsReleased *HeldRowsReleasedSubscriber,
) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if autoInvoice != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerAutoInvoice, autoInvoice.Handle))
	}
	if consignmentCreated != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerConsignmentCreated, consignmentCreated.Handle))
	}
	if consignmentDelivered != nil {
		// Replay-safe: an order already delivered or later (complete, or cancelled after delivery) is a
		// no-op that writes nothing, and the note re-links only to itself; an order not yet dispatched
		// still refuses (a real conflict, not a step applied late).
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerConsignmentDelivered, consignmentDelivered.Handle)))
	}
	if deliveryCorrected != nil {
		// Replay-safe: the order keeps the moment of its last correction, so a late or repeated one changes
		// nothing, and a delivery recorded after it stands.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDeliveryCorrected, deliveryCorrected.Handle)))
	}
	if cancelCompensation != nil {
		// Replay-safe (re-review N4): the order is cancelled for good, and orders.order_cancel_settlements holds one
		// settlement per order (its key), read under the customer's money lock before any step: a late order_cancelled
		// of a settled order does nothing, and one that never settled (a dead letter, e.g. number_series_full) settles
		// the cancel as the person chose. Until it does, the order's money waits for it (its pending tokens, its
		// invoice frozen as a credit source and target), so the replay is what releases it.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCancelCompensation, cancelCompensation.Handle)))
	}
	if policyChanged != nil {
		// Replay-safe: the replica stores a policy only when its version is newer than
		// the stored one, so a late delivery is a no-op or an improvement, never a step back.
		handlers = append(handlers,
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyChanged, policyChanged.Handle)),
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyRepublished, policyChanged.HandleRepublished)))
	}
	if heldRowsReleased != nil {
		// Not replay-safe: a dead-lettered release waits for a person (a release is a retry's cascade; the
		// inbox rows it names stay open and can be retried by hand).
		handlers = append(handlers, cqrs.NewEventHandler(HandlerHeldRowsReleased, heldRowsReleased.Handle))
	}
	return handlers
}

// ChequeTokenHandlers returns the cheque token's two handlers (orders.order_paid_by_cheque.v1 and
// orders.cheque_payment_returned.v1); a nil subscriber yields none.
func ChequeTokenHandlers(s *ChequeTokenSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: under the order's lock the take checks the order still waits for its token and that the line was
		// not returned (a cheque_return of the same cheque and presentation), so a late take never pays a returned cheque.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerTakeChequeToken, s.HandleTake)),
		// Replay-safe: the return acts only on a token_paid order whose token is that very payment (it moves the token to
		// the order's oldest other live cheque payment, or reopens the order when there is none); any other is left alone.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReturnChequeToken, s.HandleReturn)),
	}
}
