package subscribers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerName constants — CI-stable per messaging.md "stable handler
// names". Changing one of these makes every previously-processed
// message "fresh" against the inbox dedup table.
const (
	HandlerCreateConsignmentNote = "dispatch.subscribers.CreateConsignmentNoteOnOrderPacked"
)

// arch-test:idempotency-via-natural-key-precheck — dedup happens one
// call-frame down: [command.CreateConsignmentNoteHandler.Handle] runs
// GetByOrderID inside the same tx and short-circuits with
// AlreadyExisted=true on replay. The handler returns nil on that
// branch so Watermill ACKs the duplicate.

// OrderPackedIngestor turns `orders.order_packed.v1` envelopes into
// ConsignmentNote rows via [command.CreateConsignmentNoteHandler].
// Idempotent — the natural-key (OrderID) precheck inside the command
// short-circuits replays.
//
// Per ADR 0063 §4 fulfillment-saga: this subscriber is one of the
// dispatch-side participants in the order-fulfillment flow. The
// emitted ConsignmentNoteCreatedV1 propagates to subscribers in
// Notifications (operator alert) + future Carrier-integration
// subscribers (e.g. BlueDart API call).
type OrderPackedIngestor struct {
	cmd command.CreateConsignmentNoteHandler
}

// NewOrderPackedIngestor wires the subscriber.
func NewOrderPackedIngestor(cmd command.CreateConsignmentNoteHandler) *OrderPackedIngestor {
	return &OrderPackedIngestor{cmd: cmd}
}

// Handle is the typed cqrs handler for `orders.order_packed.v1`. Topic
// routing + payload decode are owned by the EventProcessor (ADR 0067);
// this is the business reaction only.
func (h *OrderPackedIngestor) Handle(ctx context.Context, evt *ordersevents.OrderPackedV1) error {
	if strings.TrimSpace(evt.OrderID) == "" || evt.TenantIDClaim == uuid.Nil {
		// retry — defensively reject malformed payload (missing IDs).
		// Producer-side bug; same rationale as decode failure.
		return errors.New("dispatch subscribers: order_packed envelope missing tenant_id or order_id")
	}

	var eta *time.Time
	if evt.ExpectedDeliveryAtUTC != nil && !evt.ExpectedDeliveryAtUTC.IsZero() {
		t := evt.ExpectedDeliveryAtUTC.UTC()
		eta = &t
	}
	_, err := h.cmd.Handle(ctx, command.CreateConsignmentNoteCommand{
		TenantID:              tenant.ID(evt.TenantIDClaim.String()),
		OrderID:               consignmentnote.OrderID(evt.OrderID),
		CustomerLeadID:        consignmentnote.LeadID(evt.CustomerLeadID),
		CarrierName:           defaultCarrierName(evt.CarrierName),
		BoxCount:              evt.BoxCount,
		WeightGrams:           evt.WeightGrams,
		ExpectedDeliveryAt:    eta,
		CreatedByMembershipID: membership.ID(evt.PackedByMembershipID),
		// Orders accepted this pack at PackedAtUTC; judge the delivery date at
		// that moment, not at the worker's clock (a late consumption or a
		// dead-letter replay must still succeed). A zero value falls back to now.
		RulesJudgedAt: evt.PackedAtUTC,
		// The note serves this pack: a reopen withdraws only a note of an earlier pack, and only a newer pack refreshes
		// it (apply credit plan 2 T8, F7).
		PackedAt: evt.PackedAtUTC,
	})
	if err != nil {
		// retry — DB hiccup or transient; idempotent so safe. A newer pack of a dispatching note is one such transient
		// state (consignmentnote.ErrDispatchInProgress, T8 re-review N1): the refresh waits for the attempt to settle. The
		// retry is the router's, bounded like any other (Retry, then PoisonQueue to common.dead_letter); this handler is
		// not ReplaySafe, so a person replays the dead letter, which is safe: the create decides by the stored pack, reopen
		// and cancel, so a late pack refreshes only a note of an older pack and is withdrawn again by a later reopen.
		return fmt.Errorf("dispatch subscribers: create consignment note: %w", err)
	}
	return nil
}

// defaultCarrierName returns "Unassigned" when the OrderPacked payload
// doesn't pre-select a carrier. Operator-side reassignment via a
// separate HTTP route updates the row in-place; the pending state
// makes this safe.
func defaultCarrierName(supplied string) string {
	s := strings.TrimSpace(supplied)
	if s == "" {
		return "Unassigned"
	}
	return s
}
