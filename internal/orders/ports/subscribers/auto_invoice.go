// Package subscribers holds the Orders module's inbound event subscribers —
// the saga participants per ADR 0063 §4. Typed cqrs handlers: the
// EventProcessor owns topic routing + payload decode; these are the business
// reactions only.
package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerAutoInvoice is the CI-stable handler name. DO NOT rename (renaming
// makes processed messages "fresh" against the inbox dedup table).
const HandlerAutoInvoice = "orders.subscribers.AutoInvoice"

// Idempotent by natural-key-precheck: InvoiceOrder's invoices.Add
// hits uq_orders_invoices_order; a replay (or a manual invoice already issued)
// surfaces invoice.ErrAlreadyExistsForOrder, which this handler treats as
// success (the number increment rolls back with the tx — gapless).

// AutoInvoiceSubscriber is the default invoicing path (ADR 0063 §4): on
// `orders.order_packed.v1` it runs InvoiceOrder so the order advances
// packed → invoiced before the Dispatch consignment-created event drives it to
// dispatched. A company that invoices at dispatch (fulfilment.invoice_timing) gets
// no invoice here: a person issues it on the manual InvoiceOrder route when the goods go.
type AutoInvoiceSubscriber struct {
	invoiceOrder command.InvoiceOrderHandler
	policy       command.PolicyReader
}

// NewAutoInvoiceSubscriber wires the subscriber.
func NewAutoInvoiceSubscriber(invoiceOrder command.InvoiceOrderHandler, policy command.PolicyReader) *AutoInvoiceSubscriber {
	return &AutoInvoiceSubscriber{invoiceOrder: invoiceOrder, policy: policy}
}

// Handle is the typed cqrs handler for `orders.order_packed.v1`.
func (h *AutoInvoiceSubscriber) Handle(ctx context.Context, evt *integrationevents.OrderPackedV1) error {
	p, err := h.policy.ReadPolicy(ctx, tenancy.ID(evt.TenantIDClaim.String()))
	if err != nil {
		return fmt.Errorf("orders auto-invoice: read policy: %w", err)
	}
	// policy-reads: fulfilment.invoice_timing
	if p.Policy.Fulfilment.InvoiceTiming == commercepolicy.InvoiceAtDispatch {
		return nil
	}
	_, err = h.invoiceOrder.Handle(ctx, command.InvoiceOrderCommand{
		TenantID:           tenancy.ID(evt.TenantIDClaim.String()),
		OrderID:            order.ID(evt.OrderID),
		IssuedByMembership: memberid.ID(evt.PackedByMembershipID),
		Author:             packer(evt),
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, invoice.ErrAlreadyExistsForOrder):
		// Already invoiced (replay or manual invoice) — idempotent success.
		return nil
	case errors.Is(err, order.ErrNotPacked):
		// The order was sent back to quotation (or cancelled) after this pack: there is nothing to invoice, and no retry
		// can change that. A repack publishes its own order_packed.
		return nil
	case errors.Is(err, order.ErrStockNotHeld):
		// Inventory holds nothing for this order, which a retry of this delivery cannot change: the order was packed held,
		// so its stock was since asked for again. A person invoices it on the manual route once it is held.
		return nil
	case errors.Is(err, quotation.ErrTaxBasisChanged):
		// A person decides what to do with the order: a retry cannot change the states.
		return messaging.NonRetryable(fmt.Errorf("orders auto-invoice: %w", err))
	case errors.Is(err, order.ErrStockExpired):
		// The held stock may no longer be sold: retrying cannot change that. The order stays packed (other batches can be
		// asked for, or it is cancelled) and this stays in the dead letters for a person.
		return messaging.NonRetryable(fmt.Errorf("orders auto-invoice: %w", err))
	case errors.Is(err, completeness.ErrMissingField):
		// The company, the buyer or a held batch misses a field invoicing needs: a retry cannot add
		// it. The order stays packed; once the field is added, a person invoices it on the manual
		// route, and this stays in the dead letters.
		return messaging.NonRetryable(fmt.Errorf("orders auto-invoice: %w", err))
	default:
		return fmt.Errorf("orders auto-invoice: %w", err)
	}
}

// packer is the invoice's issuer pair from the pack: LeadKart's operator person when staff packed inside the company's
// operator scope (their membership is the session's synthetic one), else the member who packed.
func packer(evt *integrationevents.OrderPackedV1) invoice.Issuer {
	if evt.PackedByOperatorPersonID != "" {
		return invoice.Issuer{OperatorPersonID: evt.PackedByOperatorPersonID}
	}
	return invoice.Issuer{MembershipID: memberid.ID(evt.PackedByMembershipID)}
}
