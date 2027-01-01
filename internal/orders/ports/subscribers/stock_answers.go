package subscribers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// CI-stable handler names. DO NOT rename.
const (
	HandlerStockReserved          = "orders.subscribers.StockReserved"
	HandlerStockReservationFailed = "orders.subscribers.StockReservationFailed"
)

// Idempotent by state-machine: the order takes an answer only while it awaits the request the answer names;
// a redelivered or stale answer finds another request, or an answered one, and changes nothing.

// StockAnswersSubscriber is the order's side of its stock reservation: Inventory answers held or short.
type StockAnswersSubscriber struct {
	reserved command.StockReservedHandler
	short    command.StockShortHandler
}

// NewStockAnswersSubscriber wires the subscriber.
func NewStockAnswersSubscriber(reserved command.StockReservedHandler, short command.StockShortHandler) *StockAnswersSubscriber {
	return &StockAnswersSubscriber{reserved: reserved, short: short}
}

// HandleReserved is the typed cqrs handler for `inventory.order_stock_reserved.v1`.
func (s *StockAnswersSubscriber) HandleReserved(ctx context.Context, evt *inventoryevents.OrderStockReservedV1) error {
	cmd := command.StockReservedCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID.String()),
		RequestID: evt.ReservationRequestID.String(),
	}
	for _, a := range evt.Allocations {
		row := command.BatchAllocation{
			ProductID: a.ProductID.String(), BatchID: a.BatchID.String(), BatchNumber: a.BatchNumber,
			ManufacturerName: a.ManufacturerName, ExpiryMonth: a.ExpiryMonth, MRPPaise: a.MRPPaise, Quantity: a.Quantity,
		}
		if a.ManufacturedOn != "" {
			made, err := time.Parse(time.DateOnly, a.ManufacturedOn)
			if err != nil {
				return messaging.NonRetryable(fmt.Errorf("orders stock-reserved: manufactured_on: %w", err))
			}
			row.ManufacturedOn = &made
		}
		cmd.Allocations = append(cmd.Allocations, row)
	}
	return stockAnswerErr("orders stock-reserved", s.reserved.Handle(ctx, cmd))
}

// HandleFailed is the typed cqrs handler for `inventory.stock_reservation_failed.v1`. An event that names no request
// (published before requests were named) cannot be matched and is ignored.
func (s *StockAnswersSubscriber) HandleFailed(ctx context.Context, evt *inventoryevents.StockReservationFailedV1) error {
	if evt.ReservationRequestID == uuid.Nil {
		return nil
	}
	cmd := command.StockShortCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID.String()),
		RequestID: evt.ReservationRequestID.String(),
	}
	for _, f := range evt.Shortfalls {
		cmd.Shortfalls = append(cmd.Shortfalls, order.Shortfall{
			ProductID: f.ProductID.String(), RequestedQuantity: f.RequestedQuantity, AvailableQuantity: f.AvailableQuantity,
		})
	}
	if g := evt.Gap; g != nil {
		cmd.Gap = &order.StockGap{BatchID: g.BatchID.String(), BatchNumber: g.BatchNumber, Field: g.Field}
	}
	return stockAnswerErr("orders stock-reservation-failed", s.short.Handle(ctx, cmd))
}

func stockAnswerErr(what string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, order.ErrNotFound):
		// an answer for an order that does not exist never succeeds: dead-lettered for a person
		return messaging.NonRetryable(fmt.Errorf("%s: %w", what, err))
	default:
		return fmt.Errorf("%s: %w", what, err)
	}
}

// StockAnswersHandlers returns the two stock-answer handlers; a nil subscriber yields none.
func StockAnswersHandlers(s *StockAnswersSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	// Replay-safe: each acts only on the order's current request id while the order awaits.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockReserved, s.HandleReserved)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockReservationFailed, s.HandleFailed)),
	}
}
