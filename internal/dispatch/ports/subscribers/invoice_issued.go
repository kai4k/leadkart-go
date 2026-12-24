package subscribers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerRecordInvoiceValue is the CI-stable handler name. DO NOT rename.
const HandlerRecordInvoiceValue = "dispatch.subscribers.RecordInvoiceValue"

// arch-test:idempotency-via-state-machine — the first value recorded for an order wins and is copied only onto a note
// that has none: a redelivery changes nothing.

// InvoiceIssuedSubscriber keeps the number and e-way value of each order's invoice, which the e-way rule reads.
type InvoiceIssuedSubscriber struct {
	record command.RecordInvoiceValueHandler
}

// NewInvoiceIssuedSubscriber wires the subscriber.
func NewInvoiceIssuedSubscriber(record command.RecordInvoiceValueHandler) *InvoiceIssuedSubscriber {
	return &InvoiceIssuedSubscriber{record: record}
}

// Handle is the typed cqrs handler for `orders.invoice_issued.v1`.
func (h *InvoiceIssuedSubscriber) Handle(ctx context.Context, evt *ordersevents.InvoiceIssuedV1) error {
	if strings.TrimSpace(evt.OrderID) == "" || evt.TenantIDClaim == uuid.Nil || evt.Number == "" {
		return messaging.NonRetryable(errors.New("dispatch subscribers: invoice_issued envelope missing tenant_id, order_id or number"))
	}
	err := h.record.Handle(ctx, command.RecordInvoiceValueCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), OrderID: consignmentnote.OrderID(evt.OrderID),
		InvoiceNumber: evt.Number, EwayValuePaise: evt.EwayValuePaise,
	})
	if err != nil {
		return fmt.Errorf("dispatch invoice-issued: %w", err)
	}
	return nil
}

// InvoiceIssuedHandlers returns the record's handler; a nil subscriber yields none.
func InvoiceIssuedHandlers(s *InvoiceIssuedSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: the first value wins, and a lost one leaves the e-way rule without the invoice's value.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerRecordInvoiceValue, s.Handle)),
	}
}
