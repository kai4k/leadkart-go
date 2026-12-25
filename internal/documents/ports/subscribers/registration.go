package subscribers

import "github.com/ThreeDotsLabs/watermill/components/cqrs"

// The handler names, as the dead-letter runbook lists them.
const (
	HandlerPrerenderInvoice    = "documents.subscribers.PrerenderInvoice"
	HandlerPrerenderCreditNote = "documents.subscribers.PrerenderCreditNote"
	HandlerPrerenderReceipt    = "documents.subscribers.PrerenderReceipt"
	HandlerPrerenderDebitNote  = "documents.subscribers.PrerenderDebitNote"
	HandlerPrerenderJobWork    = "documents.subscribers.PrerenderJobWorkChallan"
	HandlerPrerenderPackSlip   = "documents.subscribers.PrerenderPackingSlip"
)

// Handlers returns the module's cqrs handlers. None is replay-safe: each issues a document.
//
// arch-test:idempotency-via-dedup-ledger — the rendition key (tenant, kind, source, version, variant)
// is the ledger: an archived file is read back, never printed twice.
func Handlers(p *Prerender) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerPrerenderInvoice, p.HandleInvoiceIssued),
		cqrs.NewEventHandler(HandlerPrerenderCreditNote, p.HandleCreditNoteIssued),
		cqrs.NewEventHandler(HandlerPrerenderReceipt, p.HandleReceiptRecorded),
		cqrs.NewEventHandler(HandlerPrerenderDebitNote, p.HandleDebitNoteIssued),
		cqrs.NewEventHandler(HandlerPrerenderJobWork, p.HandleJobWorkSent),
		cqrs.NewEventHandler(HandlerPrerenderPackSlip, p.HandleConsignmentNoteDispatched),
	}
}
