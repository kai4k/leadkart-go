package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// ErrNoPurchaseTx is returned by a purchase stock step called with a ctx that carries no transaction.
// Both steps are only ever one part of the goods-receipt or debit-note transaction (ADR 0072 shape);
// run on their own they would write stock without its document. They fail closed instead.
var ErrNoPurchaseTx = errors.New("purchase stock step: no active transaction in ctx (call from the document's transaction)")

// PurchaseStock binds Purchase's two stock steps to Inventory's commands: a goods receipt takes stock
// in (the batch is found or created, accepted plus free units come in as one inbound movement), a debit
// note sends quarantined units back to the manufacturer. The commands and every repository they call
// join the transaction in ctx, and the bridge refuses a ctx that carries none.
type PurchaseStock struct {
	Receive inventorycommand.ReceivePurchasedStockHandler
	Return  inventorycommand.ReturnStockToMakerHandler
}

var (
	_ purchasecommand.StockReceiver = PurchaseStock{}
	_ purchasecommand.StockReturner = PurchaseStock{}
)

// ReceiveStock runs the Inventory receive step inside the receipt's transaction and translates
// Inventory's refusals into Purchase's.
func (b PurchaseStock) ReceiveStock(ctx context.Context, r purchasecommand.ReceiveStockRequest) (purchasecommand.ReceiveStockResult, error) {
	if _, ok := pg.TxFromContext(ctx); !ok {
		return purchasecommand.ReceiveStockResult{}, ErrNoPurchaseTx
	}
	res, err := b.Receive.Handle(ctx, inventorycommand.ReceivePurchasedStockCommand{
		TenantID: r.TenantID, ProductID: product.ID(r.ProductID), ActorMembershipID: r.Actor, BatchNumber: r.BatchNumber,
		ManufactureDate: r.ManufactureDate, ExpiryDate: r.ExpiryDate, ManufacturerName: r.ManufacturerName,
		ManufacturingLicenceNumber: r.ManufacturingLicenceNumber, MRPPaise: r.MRPPaise, LandedRatePaise: r.LandedRatePaise,
		Quantity: r.Quantity, SourceReference: r.Reference,
	})
	if me, ok := errors.AsType[*inventorycommand.MakerError](err); ok {
		// a new batch whose printed maker is refused: the receipt answers it on the line (422 validation_failed)
		return purchasecommand.ReceiveStockResult{}, &purchasecommand.MakerError{Field: me.Field, Code: me.Code}
	}
	switch {
	case err == nil:
		return purchasecommand.ReceiveStockResult{BatchID: res.BatchID.String(), Warnings: res.Warnings}, nil
	case errors.Is(err, inventorycommand.ErrBatchMismatch):
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrBatchMismatch, err)
	case errors.Is(err, batch.ErrExpired):
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrBatchExpired, err)
	case errors.Is(err, product.ErrNotFound):
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrProductNotFound, err)
	case errors.Is(err, product.ErrInactive):
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrProductInactive, err)
	case errors.Is(err, batch.ErrBatchNumberTaken):
		// two receipts created the same new batch at once: the later one is a conflict, never a 500
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrBatchConflict, err)
	case errors.Is(err, batch.ErrManufactureDateInFuture), errors.Is(err, batch.ErrInvalid):
		return purchasecommand.ReceiveStockResult{}, fmt.Errorf("%w: %w", purchasecommand.ErrBatchInvalid, err)
	}
	return purchasecommand.ReceiveStockResult{}, err
}

// ReturnStock runs the Inventory return step inside the debit note's transaction and translates
// Inventory's refusals into Purchase's.
func (b PurchaseStock) ReturnStock(ctx context.Context, r purchasecommand.ReturnStockRequest) error {
	if _, ok := pg.TxFromContext(ctx); !ok {
		return ErrNoPurchaseTx
	}
	err := b.Return.Handle(ctx, inventorycommand.ReturnStockToMakerCommand{
		TenantID: r.TenantID, BatchID: batch.ID(r.BatchID), ActorMembershipID: r.Actor, Quantity: r.Quantity, SourceReference: r.Reference,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, batch.ErrNotFound):
		return fmt.Errorf("%w: %w", purchasecommand.ErrBatchNotFound, err)
	case errors.Is(err, batch.ErrInsufficientQuarantined):
		return fmt.Errorf("%w: %w", purchasecommand.ErrNotQuarantined, err)
	}
	return err
}
