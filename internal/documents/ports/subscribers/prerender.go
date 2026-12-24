// Package subscribers is the documents module's event consumers.
package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type renderer interface {
	Handle(ctx context.Context, cmd command.RenderDocumentCommand) (command.RenderResult, error)
}

// Prerender archives a sales document as soon as it is issued, so its first print is already there.
type Prerender struct {
	render renderer
	log    *slog.Logger
}

// NewPrerender wires the subscriber.
func NewPrerender(render renderer, log *slog.Logger) *Prerender {
	return &Prerender{render: render, log: log}
}

// HandleInvoiceIssued is the typed cqrs handler for `orders.invoice_issued.v1`.
func (p *Prerender) HandleInvoiceIssued(ctx context.Context, e *ordersevents.InvoiceIssuedV1) error {
	return p.archive(ctx, tenancy.ID(e.TenantIDClaim.String()), kind.Invoice, e.InvoiceID)
}

// HandleCreditNoteIssued is the typed cqrs handler for `orders.credit_note_issued.v1`.
func (p *Prerender) HandleCreditNoteIssued(ctx context.Context, e *ordersevents.CreditNoteIssuedV1) error {
	return p.archive(ctx, tenancy.ID(e.TenantIDClaim.String()), kind.CreditNote, e.CreditNoteID)
}

// HandleReceiptRecorded is the typed cqrs handler for `orders.receipt_recorded.v2`.
func (p *Prerender) HandleReceiptRecorded(ctx context.Context, e *ordersevents.ReceiptRecordedV2) error {
	return p.archive(ctx, tenancy.ID(e.TenantIDClaim.String()), kind.Receipt, e.ReceiptID)
}

// archive renders both files (the print variant archives the share copy too). The rendition key makes
// a redelivery a read.
//
// arch-test:idempotency-via-dedup-ledger — the rendition key (tenant, kind, source, version, variant) is the ledger.
func (p *Prerender) archive(ctx context.Context, tenantID tenancy.ID, slug kind.Slug, sourceID string) error {
	res, err := p.render.Handle(ctx, command.RenderDocumentCommand{
		TenantID: tenantID, Kind: slug, SourceID: sourceID, Variant: rendition.VariantPrint,
		Scope: leadscope.Resolve(leadscope.Input{All: true}, nil), Trigger: rendition.TriggerIssued,
	})
	if errors.Is(err, printdoc.ErrSourceNotFound) || errors.Is(err, printdoc.ErrSourceNotReady) {
		p.log.WarnContext(ctx, "documents: nothing to pre-render", "kind", slug, "source_id", sourceID, "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("pre-render %s %s: %w", slug, sourceID, err)
	}
	return res.Body.Close()
}
