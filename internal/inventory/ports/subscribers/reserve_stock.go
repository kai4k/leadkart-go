// Package subscribers holds the Inventory module's inbound event consumers.
// Per ADR 0063 §4 (true-hold reservation), Inventory reacts to the Orders
// lifecycle to keep stock holds honest:
//
//	orders.order_confirmed.v1 → reserve FEFO stock (oversell guard)
//	orders.order_cancelled.v1 → release the hold (if still held)
//	orders.order_reopened.v1  → release the hold once per request, void a reserve not yet run, answer
//	                            inventory.order_stock_released.v1 (apply credit plan 2 T8)
//
// The hold is shipped by the dispatch saga's Inventory step when the goods leave
// (ADR 0086), not by this event: orders.order_packed.v1 no longer touches stock.
//
// Cross-module by integration event only — Inventory imports the Orders
// integrationevents contract, never its domain/app (the sanctioned EDA seam).
package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerReserveStock and HandlerReserveStockOnRetry are the CI-stable handler names. DO NOT rename.
const (
	HandlerReserveStock        = "inventory.subscribers.ReserveStock"
	HandlerReserveStockOnRetry = "inventory.subscribers.ReserveStockOnRetry"
)

// arch-test:idempotency-via-dedup-ledger — the reserve is decided once per reservation
// request id in inventory.stock_requests (written in the reserve's transaction), so a
// redelivered order_confirmed.v1, or one the order's return to quotation voided first,
// reserves nothing (router IdempotencyMiddleware is primary).

// ReserveStockSubscriber reserves FEFO stock for a confirmed order
// (orders.order_confirmed.v1). The reserve handler answers by event:
// OrderStockReservedV1 with the held batches, or StockReservationFailedV1
// (nothing reserved) — the order is accepted but flagged, never silently oversold.
type ReserveStockSubscriber struct {
	reserve command.ReserveOrderStockHandler
	log     *slog.Logger
}

// NewReserveStockSubscriber wires the subscriber. log is required.
func NewReserveStockSubscriber(reserve command.ReserveOrderStockHandler, log *slog.Logger) *ReserveStockSubscriber {
	if log == nil {
		panic("subscribers: NewReserveStockSubscriber log required")
	}
	return &ReserveStockSubscriber{reserve: reserve, log: log}
}

// Handle is the typed cqrs handler for orders.order_confirmed.v1.
func (h *ReserveStockSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderConfirmedV1) error {
	return h.reserveOrder(ctx, reservationAsk{tenantID: evt.TenantIDClaim, orderID: evt.OrderID,
		requestID: evt.ReservationRequestID, by: evt.ConfirmedByMembershipID, items: evt.Items})
}

// HandleRetried is the typed cqrs handler for orders.order_stock_reservation_retried.v1: the whole order again, under
// the request the event names.
func (h *ReserveStockSubscriber) HandleRetried(ctx context.Context, evt *ordersevents.OrderStockReservationRetriedV1) error {
	return h.reserveOrder(ctx, reservationAsk{tenantID: evt.TenantIDClaim, orderID: evt.OrderID,
		requestID: evt.ReservationRequestID, by: evt.RetriedByMembershipID, items: evt.Items})
}

// reservationAsk is what either event asks Inventory to hold.
type reservationAsk struct {
	tenantID               uuid.UUID
	orderID, requestID, by string
	items                  []ordersevents.OrderLineItem
}

func (h *ReserveStockSubscriber) reserveOrder(ctx context.Context, ask reservationAsk) error {
	lines := aggregateLines(ask.items)
	if len(lines) == 0 {
		return nil // nothing to reserve
	}
	requestID, perr := uuid.Parse(ask.requestID)
	if perr != nil {
		// Orders mints the request with every ask (apply credit plan 2 T8): an ask without one never succeeds,
		// and reserving it under no request could not be voided by the order's return to quotation.
		return messaging.NonRetryable(fmt.Errorf("inventory reserve-stock: order %s: reservation request id %q: %w", ask.orderID, ask.requestID, perr))
	}
	res, err := h.reserve.Handle(ctx, command.ReserveOrderStockCommand{
		TenantID:          tenancy.ID(ask.tenantID.String()),
		OrderID:           ask.orderID,
		RequestID:         requestID,
		ActorMembershipID: memberid.ID(ask.by),
		Lines:             lines,
	})
	if err != nil {
		return fmt.Errorf("inventory reserve-stock: %w", err)
	}
	switch {
	case res.AlreadyReserved:
		// a redelivery: the hold is already there
	case res.Voided:
		// the order went back to quotation before this reserve ran: its release voided the request, nothing is held
	case res.Gap != nil:
		// A batch waiting for its expiry or MRP could fill the order: the shortfall is emitted and
		// nothing is reserved; the gap is named for whoever fills it.
		h.log.WarnContext(ctx, "inventory: reservation shortfall — a batch misses a field, fill it to sell",
			"order_id", ask.orderID, "batch_id", res.Gap.RecordID, "batch_number", res.Gap.RecordName, "field", res.Gap.Field)
	case len(res.Shortfalls) > 0:
		h.log.WarnContext(ctx, "inventory: reservation shortfall — order accepted but stock insufficient, ops alert emitted",
			"order_id", ask.orderID, "shortfall_lines", len(res.Shortfalls))
		if res.GapUnknown != nil {
			h.log.WarnContext(ctx, "inventory: reservation shortfall — could not look for a batch waiting for a field",
				"order_id", ask.orderID, "err", res.GapUnknown)
		}
	}
	return nil
}

// aggregateLines sums quantities per product so a duplicate product across
// order lines reserves once against the shared available pool (avoids
// double-counting available at plan time). The product's sale rate is its
// highest across those lines: every unit allocated must carry an MRP that
// covers it (DPCO).
func aggregateLines(items []ordersevents.OrderLineItem) []command.ReserveLine {
	byProduct := make(map[string]*command.ReserveLine, len(items))
	order := make([]string, 0, len(items))
	for _, it := range items {
		l, seen := byProduct[it.ProductID]
		if !seen {
			l = &command.ReserveLine{ProductID: product.ID(it.ProductID)}
			byProduct[it.ProductID] = l
			order = append(order, it.ProductID)
		}
		l.Quantity += int64(it.Quantity) + int64(it.FreeQuantity)
		l.UnitSalePaise = max(l.UnitSalePaise, it.UnitSalePaise)
	}
	lines := make([]command.ReserveLine, 0, len(order))
	for _, pid := range order {
		lines = append(lines, *byProduct[pid])
	}
	return lines
}
