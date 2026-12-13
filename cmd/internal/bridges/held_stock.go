// Package bridges holds the composition-root bindings that let one module ask
// another a question without importing it. Both host binaries (cmd/api, cmd/worker)
// build the same ones from here.
package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// HeldStockExpiry binds the Orders expiry guard (does this order hold stock past its
// printed expiry) to the Inventory query. Orders asks it at the pack and again when it
// issues the invoice.
type HeldStockExpiry struct {
	Held inventoryquery.OrderHoldExpiryHandler
}

// HoldsExpiredStock answers Orders' question from Inventory's read.
func (b HeldStockExpiry) HoldsExpiredStock(ctx context.Context, tenantID tenant.ID, orderID order.ID) (bool, error) {
	return b.Held.Handle(ctx, inventoryquery.OrderHoldExpiryQuery{TenantID: tenantID, OrderID: orderID.String()})
}

// HeldStockInvoiceGap binds the Orders invoice guard (does this order hold a batch without a batch number or a printed MRP) to
// the Inventory query; the read joins the invoice's transaction.
type HeldStockInvoiceGap struct {
	Held inventoryquery.OrderHoldInvoiceGapHandler
}

var _ orderscommand.HeldStockInvoiceGapReader = HeldStockInvoiceGap{}

// HeldBatchMissingForInvoice answers Orders' question from Inventory's read.
func (b HeldStockInvoiceGap) HeldBatchMissingForInvoice(ctx context.Context, tenantID tenant.ID, orderID order.ID) (orderscommand.HeldBatch, bool, error) {
	got, err := b.Held.Handle(ctx, inventoryquery.OrderHoldInvoiceGapQuery{TenantID: tenantID, OrderID: orderID.String()})
	return orderscommand.HeldBatch{ID: got.Batch.ID, Number: got.Batch.Number, Field: got.Field}, got.Found, err
}
