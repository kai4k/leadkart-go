package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// Idempotent by router-middleware: the cqrs handlers built here are registered via
// messaging.Router.AddCqrsHandler, which attaches IdempotencyMiddleware to every handler.

// The handler names are the inbox dedup keys: renaming one reprocesses its events.
const (
	HandlerCallLogged            = "analytics.subscribers.CallLogged"
	HandlerStageChanged          = "analytics.subscribers.StageChanged"
	HandlerLeadAssigned          = "analytics.subscribers.LeadAssigned"
	HandlerLeadsRegistered       = "analytics.subscribers.LeadsRegistered"
	HandlerPurchaseAttached      = "analytics.subscribers.PurchaseAttached"
	HandlerLeadConverted         = "analytics.subscribers.LeadConverted"
	HandlerLeadLost              = "analytics.subscribers.LeadLost"
	HandlerReminderCreated       = "analytics.subscribers.ReminderCreated"
	HandlerReminderDone          = "analytics.subscribers.ReminderDone"
	HandlerReminderCancelled     = "analytics.subscribers.ReminderCancelled"
	HandlerReminderReassigned    = "analytics.subscribers.ReminderReassigned"
	HandlerReminderRescheduled   = "analytics.subscribers.ReminderRescheduled"
	HandlerTaskCompleted         = "analytics.subscribers.TaskCompleted"
	HandlerQuotationCreated      = "analytics.subscribers.QuotationCreated"
	HandlerOrderConfirmed        = "analytics.subscribers.OrderConfirmed"
	HandlerOrderReopened         = "analytics.subscribers.OrderReopened"
	HandlerOrderCancelled        = "analytics.subscribers.OrderCancelled"
	HandlerOrderPacked           = "analytics.subscribers.OrderPacked"
	HandlerOrderDispatched       = "analytics.subscribers.OrderDispatched"
	HandlerInvoiceIssued         = "analytics.subscribers.InvoiceIssued"
	HandlerCreditNoteIssued      = "analytics.subscribers.CreditNoteIssued" //nolint:gosec // G101: handler name, not a credential
	HandlerReceiptRecorded       = "analytics.subscribers.ReceiptRecorded"
	HandlerReceiptCancelled      = "analytics.subscribers.ReceiptCancelled"
	HandlerChequePaid            = "analytics.subscribers.ChequePaid"
	HandlerChequeReturned        = "analytics.subscribers.ChequeReturned"
	HandlerAdvanceRefunded       = "analytics.subscribers.AdvanceRefunded"
	HandlerAdvanceRefundReversed = "analytics.subscribers.AdvanceRefundReversed"
	HandlerCreditApplied         = "analytics.subscribers.CreditApplied"  //nolint:gosec // G101: handler name, not a credential
	HandlerCreditReversed        = "analytics.subscribers.CreditReversed" //nolint:gosec // G101: handler name, not a credential
	HandlerLeadPurchased         = "analytics.subscribers.LeadPurchased"
)

// Handlers returns the analytics cqrs handlers. A nil subscriber is skipped. Replay-safe: every one inserts facts keyed by their source record.
func Handlers(s *FactsSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCallLogged, s.CallLogged)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStageChanged, s.StageChanged)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadAssigned, s.LeadAssigned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadsRegistered, s.LeadsRegistered)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPurchaseAttached, s.PurchaseAttached)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadConverted, s.LeadConverted)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadLost, s.LeadLost)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderCreated, s.ReminderCreated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderDone, s.ReminderDone)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderCancelled, s.ReminderCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderReassigned, s.ReminderReassigned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReminderRescheduled, s.ReminderRescheduled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerTaskCompleted, s.TaskCompleted)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerQuotationCreated, s.QuotationCreated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderConfirmed, s.OrderConfirmed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderReopened, s.OrderReopened)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderCancelled, s.OrderCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderPacked, s.OrderPacked)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderDispatched, s.OrderDispatched)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerInvoiceIssued, s.InvoiceIssued)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCreditNoteIssued, s.CreditNoteIssued)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReceiptRecorded, s.ReceiptRecorded)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReceiptCancelled, s.ReceiptCancelled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerChequePaid, s.ChequePaid)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerChequeReturned, s.ChequeReturned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerAdvanceRefunded, s.AdvanceRefunded)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerAdvanceRefundReversed, s.AdvanceRefundReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCreditApplied, s.CreditApplied)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCreditReversed, s.CreditReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadPurchased, s.LeadPurchased)),
	}
}
