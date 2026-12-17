package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// CI-stable handler names. DO NOT rename.
const (
	HandlerReleaseStock = "inventory.subscribers.ReleaseStock"
	// HandlerReleaseOnOrderReopened releases the stock of an order sent back to quotation (apply credit plan 2 T8).
	HandlerReleaseOnOrderReopened = "inventory.subscribers.ReleaseOnOrderReopened"
)

// arch-test:idempotency-via-outstanding-ledger — release no-ops when the order's
// outstanding hold is already zero (a prior release drained it, or it was
// shipped at dispatch), so a redelivered order_cancelled.v1 releases nothing twice.
// The reopen's release (HandleReopened) is decided once per release request id in
// inventory.stock_requests and answered again from the row.

// ReleaseStockSubscriber returns an order's outstanding reservation to
// available when the order is cancelled (orders.order_cancelled.v1). It is
// PriorState-agnostic: the ledger says what is still held, so a cancel before
// dispatch releases the hold while a cancel after the shipment (ledger already zero)
// no-ops — the shipped goods are an operator return, handled elsewhere. It also
// releases an order sent back to quotation (orders.order_reopened.v1) and answers
// orders with inventory.order_stock_released.v1.
type ReleaseStockSubscriber struct {
	release  command.ReleaseOrderStockHandler
	reopened command.ReleaseReopenedOrderStockHandler
	log      *slog.Logger
}

// NewReleaseStockSubscriber wires the subscriber. log is required.
func NewReleaseStockSubscriber(release command.ReleaseOrderStockHandler, reopened command.ReleaseReopenedOrderStockHandler, log *slog.Logger) *ReleaseStockSubscriber {
	if log == nil {
		panic("subscribers: NewReleaseStockSubscriber log required")
	}
	return &ReleaseStockSubscriber{release: release, reopened: reopened, log: log}
}

// Handle is the typed cqrs handler for orders.order_cancelled.v1.
func (h *ReleaseStockSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderCancelledV1) error {
	_, err := h.release.Handle(ctx, command.ReleaseOrderStockCommand{
		TenantID:          tenant.ID(evt.TenantIDClaim.String()),
		OrderID:           evt.OrderID,
		ActorMembershipID: membership.ID(evt.CancelledByMembership),
		Reason:            evt.Reason,
	})
	if err != nil {
		return fmt.Errorf("inventory release-stock: %w", err)
	}
	return nil
}

// HandleReopened is the typed cqrs handler for orders.order_reopened.v1: the order's hold is released once per release
// request, the confirm's reservation voided when it has not run, and the answer sent.
func (h *ReleaseStockSubscriber) HandleReopened(ctx context.Context, evt *ordersevents.OrderReopenedV1) error {
	orderID, oerr := uuid.Parse(evt.OrderID)
	releaseID, rerr := uuid.Parse(evt.ReleaseRequestID)
	reservationID := uuid.Nil
	var verr error
	if evt.ReservationRequestID != "" {
		reservationID, verr = uuid.Parse(evt.ReservationRequestID)
	}
	if oerr != nil || rerr != nil || verr != nil {
		// a malformed event never succeeds: dead-lettered for a person
		return messaging.NonRetryable(fmt.Errorf("inventory release-on-reopen: malformed ids (order %q, release %q, reservation %q)",
			evt.OrderID, evt.ReleaseRequestID, evt.ReservationRequestID))
	}
	if err := h.reopened.Handle(ctx, command.ReleaseReopenedOrderStockCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: orderID, ReleaseRequestID: releaseID, ReservationRequestID: reservationID,
		Actor: membership.ID(evt.ByMembershipID),
	}); err != nil {
		return fmt.Errorf("inventory release-on-reopen: %w", err)
	}
	return nil
}
