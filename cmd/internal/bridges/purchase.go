package bridges

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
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

// PurchaseProducts binds Purchase's question (what does the catalogue say of this product) to the
// Inventory product repository.
type PurchaseProducts struct {
	Products product.Repository
}

var _ purchasecommand.ProductFinder = PurchaseProducts{}

// Product answers the catalogue facts a document line stamps.
func (b PurchaseProducts) Product(ctx context.Context, tenantID tenant.ID, productID string) (purchasecommand.ItemFacts, error) {
	p, err := b.Products.GetByID(ctx, tenantID, product.ID(productID))
	if err != nil {
		if errors.Is(err, product.ErrNotFound) {
			return purchasecommand.ItemFacts{}, purchasecommand.ErrProductNotFound
		}
		return purchasecommand.ItemFacts{}, fmt.Errorf("purchase products: %w", err)
	}
	return purchasecommand.ItemFacts{Name: p.Name(), HSN: p.HSNCode(), GSTRateBps: p.GSTRateBps(), Active: p.IsActive()}, nil
}

// PurchaseLowStock binds Purchase's reorder suggestions to Inventory's low-stock read (the query of the
// Home's low-stock alert, so both agree).
type PurchaseLowStock struct {
	Inventory *inventoryadapters.HomeFacts
}

var _ purchasequery.LowStockReader = PurchaseLowStock{}

// ProductsBelowReorder answers the products under their reorder level, sellable units only.
func (b PurchaseLowStock) ProductsBelowReorder(ctx context.Context, tenantID tenant.ID, today time.Time, limit int) ([]purchasequery.LowStockItem, error) {
	rows, err := b.Inventory.ProductsBelowReorder(ctx, tenantID, today, limit)
	if err != nil {
		return nil, err
	}
	out := make([]purchasequery.LowStockItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, purchasequery.LowStockItem{ItemID: r.ProductID, Name: r.ProductName, OnHand: r.OnHand, ReorderLevel: r.ReorderLevel})
	}
	return out, nil
}

// PolicyReplicaReader is the read side of an event-fed replica of the company commerce policy (ADR 0070).
type PolicyReplicaReader interface {
	ReadPolicy(ctx context.Context, tenantID tenant.ID) (commercepolicy.Versioned, error)
}

// PurchaseTolerances binds Purchase's tolerances question (PUR-M4) to the commerce policy replica its
// receipt's stock step already reads (Inventory's): the policy's purchase group, joining the
// transaction on ctx.
type PurchaseTolerances struct {
	Policy PolicyReplicaReader
}

var _ purchasecommand.TolerancesReader = PurchaseTolerances{}

// PurchaseTolerances answers the company's purchase tolerances (the defaults where none is stored).
func (b PurchaseTolerances) PurchaseTolerances(ctx context.Context, tenantID tenant.ID) (purchasecommand.Tolerances, error) {
	v, err := b.Policy.ReadPolicy(ctx, tenantID)
	if err != nil {
		return purchasecommand.Tolerances{}, fmt.Errorf("purchase tolerances: %w", err)
	}
	p := v.Policy.Purchase
	return purchasecommand.Tolerances{OverReceiptBps: p.OverReceiptBps, RateToleranceBps: p.RateToleranceBps,
		InvoiceTotalTolerancePaise: p.InvoiceTotalTolerancePaise}, nil
}

// PurchaseCompany binds Purchase's question (which state is this company in) to Identity's tenant
// repository: the first two digits of the company's GSTIN.
type PurchaseCompany struct {
	Tenants tenant.Repository
}

var _ purchasecommand.CompanyStateResolver = PurchaseCompany{}

// StateCode answers the company's GST state code, or ErrCompanyGSTINMissing when it has no GSTIN.
func (b PurchaseCompany) StateCode(ctx context.Context, tenantID tenant.ID) (string, error) {
	t, err := b.Tenants.GetByID(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("purchase company state: %w", err)
	}
	g := t.Statutory().GST()
	if g.IsZero() {
		return "", purchasecommand.ErrCompanyGSTINMissing
	}
	return fmt.Sprintf("%02d", g.StateCode()), nil
}
