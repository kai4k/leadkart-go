package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// A confirmed order learns its stock from Inventory's answers: held (with the batches) or short (with what is missing).
// Each answer names the reservation request it answers; the order acts only on the one it still waits for.

// BatchAllocation is one batch Inventory holds for an order, as the order keeps it.
type BatchAllocation struct {
	ProductID, BatchID, BatchNumber, ExpiryMonth string
	ManufacturerName                             string
	ManufacturedOn                               *time.Time
	MRPPaise, Quantity                           int64
}

// BatchAllocationWriter keeps the batches held for an order: the rows of requestID become the current ones, earlier
// requests' rows are kept as superseded. requestedBy is the member whose action asked for the reservation.
type BatchAllocationWriter interface {
	ReplaceCurrent(ctx context.Context, tid tenancy.ID, orderID, requestID string, rows []BatchAllocation,
		requestedBy memberid.ID, at time.Time) error
}

// StockReservedCommand is Inventory's answer that it holds the stock for request RequestID.
type StockReservedCommand struct {
	TenantID    tenancy.ID
	OrderID     order.ID
	RequestID   string
	Allocations []BatchAllocation
}

// StockShortCommand is Inventory's answer that it cannot hold the stock for request RequestID.
type StockShortCommand struct {
	TenantID   tenancy.ID
	OrderID    order.ID
	RequestID  string
	Shortfalls []order.Shortfall
	Gap        *order.StockGap
}

// StockReservedHandler records on the order that Inventory holds its stock.
type StockReservedHandler struct {
	uow         pg.TenantUnitOfWork
	orders      order.Repository
	allocations BatchAllocationWriter
	now         func() time.Time
}

// NewStockReservedHandler wires the handler.
func NewStockReservedHandler(uow pg.TenantUnitOfWork, orders order.Repository, allocations BatchAllocationWriter,
	now func() time.Time,
) StockReservedHandler {
	if uow == nil || orders == nil || allocations == nil || now == nil {
		panic("command: NewStockReservedHandler requires the unit of work, orders, allocations and clock")
	}
	return StockReservedHandler{uow: uow, orders: orders, allocations: allocations, now: now}
}

// Handle marks the order's stock held and keeps the batches, both in one transaction. A stale answer or a redelivery
// changes nothing.
//
// Accepted exception to one aggregate per transaction: order_batch_allocations is a projection of this answer, written
// only when the order's request id takes it, so a stale answer cannot replace the current rows. The rows must never grow
// behaviour of their own.
func (h StockReservedHandler) Handle(ctx context.Context, cmd StockReservedCommand) error {
	at := h.now()
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		held, requestedBy := false, memberid.ID("")
		if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			held, requestedBy = o.StockReserved(cmd.RequestID, at), o.StockRequestedBy()
			return held, nil
		}); err != nil || !held {
			return err
		}
		return h.allocations.ReplaceCurrent(ctx, cmd.TenantID, cmd.OrderID.String(), cmd.RequestID, cmd.Allocations, requestedBy, at)
	})
	if err != nil {
		return fmt.Errorf("orders stock_reserved: %w", err)
	}
	return nil
}

// StockShortHandler records on the order what Inventory could not hold.
type StockShortHandler struct {
	orders order.Repository
	now    func() time.Time
}

// NewStockShortHandler wires the handler.
func NewStockShortHandler(orders order.Repository, now func() time.Time) StockShortHandler {
	if orders == nil || now == nil {
		panic("command: NewStockShortHandler requires the orders and clock")
	}
	return StockShortHandler{orders: orders, now: now}
}

// Handle marks the order short, under the same conditions as [StockReservedHandler.Handle].
func (h StockShortHandler) Handle(ctx context.Context, cmd StockShortCommand) error {
	if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		return o.StockShort(cmd.RequestID, cmd.Shortfalls, cmd.Gap, h.now()), nil
	}); err != nil {
		return fmt.Errorf("orders stock_short: %w", err)
	}
	return nil
}
