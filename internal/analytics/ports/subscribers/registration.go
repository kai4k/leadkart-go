package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-router-middleware — the cqrs handlers built here are registered via
// messaging.Router.AddCqrsHandler, which attaches IdempotencyMiddleware to every handler.

// Handlers returns the analytics cqrs handlers. A nil subscriber is skipped. The handler names are
// stable: DO NOT rename. Replay-safe: every one inserts facts keyed by their source record.
func Handlers(s *FactsSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.CallLogged", s.CallLogged)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.StageChanged", s.StageChanged)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.LeadAssigned", s.LeadAssigned)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.LeadsRegistered", s.LeadsRegistered)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.PurchaseAttached", s.PurchaseAttached)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.LeadConverted", s.LeadConverted)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.LeadLost", s.LeadLost)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReminderCreated", s.ReminderCreated)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReminderDone", s.ReminderDone)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReminderCancelled", s.ReminderCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReminderReassigned", s.ReminderReassigned)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReminderRescheduled", s.ReminderRescheduled)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.TaskCompleted", s.TaskCompleted)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.QuotationCreated", s.QuotationCreated)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.OrderConfirmed", s.OrderConfirmed)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.OrderReopened", s.OrderReopened)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.OrderCancelled", s.OrderCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.OrderPacked", s.OrderPacked)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.OrderDispatched", s.OrderDispatched)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.InvoiceIssued", s.InvoiceIssued)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.CreditNoteIssued", s.CreditNoteIssued)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReceiptRecorded", s.ReceiptRecorded)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ReceiptCancelled", s.ReceiptCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ChequePaid", s.ChequePaid)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.ChequeReturned", s.ChequeReturned)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.AdvanceRefunded", s.AdvanceRefunded)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.AdvanceRefundReversed", s.AdvanceRefundReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.CreditApplied", s.CreditApplied)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.CreditReversed", s.CreditReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler("analytics.subscribers.LeadPurchased", s.LeadPurchased)),
	}
}
