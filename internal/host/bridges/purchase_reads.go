package bridges

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// PurchaseProducts binds Purchase's question (what does the catalogue say of this product) to
// Inventory's ProductFactsHandler.
type PurchaseProducts struct {
	Query inventoryquery.ProductFactsHandler
}

var _ purchasecommand.ProductFinder = PurchaseProducts{}

// Product answers the catalogue facts a document line stamps. A product imported without a rate answers
// GSTRateSet false: Purchase refuses the line (H2).
func (b PurchaseProducts) Product(ctx context.Context, tenantID tenancy.ID, productID string) (purchasecommand.ItemFacts, error) {
	got, err := b.Query.Handle(ctx, inventoryquery.ProductFactsQuery{TenantID: tenantID, IDs: []string{productID}})
	if err != nil {
		return purchasecommand.ItemFacts{}, err
	}
	f, ok := got[productID]
	if !ok {
		return purchasecommand.ItemFacts{}, purchasecommand.ErrProductNotFound
	}
	return purchasecommand.ItemFacts{Name: f.Name, HSN: f.HSN, GSTRateBps: int(f.GSTRateBps), GSTRateSet: f.GSTRateSet, Active: f.Active}, nil
}

// PurchaseLowStock binds Purchase's reorder suggestions to Inventory's ProductsBelowReorderHandler (the
// low-stock read of the Home's alert, so both agree).
type PurchaseLowStock struct {
	Query inventoryquery.ProductsBelowReorderHandler
}

var _ purchasequery.LowStockReader = PurchaseLowStock{}

// ProductsBelowReorder answers the products under their reorder level, sellable units only.
func (b PurchaseLowStock) ProductsBelowReorder(ctx context.Context, tenantID tenancy.ID, today time.Time, onOrder map[string]int64, limit int) ([]purchasequery.LowStockItem, error) {
	rows, err := b.Query.Handle(ctx, inventoryquery.ProductsBelowReorderQuery{TenantID: tenantID, Today: today, OnOrder: onOrder, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]purchasequery.LowStockItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, purchasequery.LowStockItem{ItemID: r.ProductID, Name: r.ProductName, OnHand: r.OnHand, ReorderLevel: r.ReorderLevel})
	}
	return out, nil
}

// PurchaseCompany binds Purchase's question (which state is this company in) to Identity's
// CompanyGSTHandler: the facts only (the first two digits of the company's GSTIN); the rule for a missing
// GSTIN is Purchase's ([company.GST.State]).
type PurchaseCompany struct {
	Query identityquery.CompanyGSTHandler
}

var (
	_ purchasecommand.CompanyStateResolver = PurchaseCompany{}
	_ purchasequery.CompanyStateReader     = PurchaseCompany{}
)

// CompanyGST answers the company as recorded: StateCode "" when it has no GSTIN (Purchase refuses).
func (b PurchaseCompany) CompanyGST(ctx context.Context, tenantID tenancy.ID) (company.GST, error) {
	v, err := b.Query.Handle(ctx, identityquery.CompanyGSTQuery{TenantID: tenantID})
	if err != nil {
		return company.GST{}, err
	}
	return company.GST{ID: tenantID.String(), Name: v.Name, StateCode: v.StateCode}, nil
}

// PurchaseReceiptJudge binds Purchase's question (which lines of this receipt would Inventory refuse) to
// Inventory's JudgeReceiptHandler: the verdicts are Inventory's rule, answered before the receipt is posted.
type PurchaseReceiptJudge struct {
	Query inventoryquery.JudgeReceiptHandler
}

var _ purchasecommand.ReceiptAssessor = PurchaseReceiptJudge{}

// JudgeReceipt asks Inventory to judge the lines, in line order.
func (b PurchaseReceiptJudge) JudgeReceipt(ctx context.Context, tenantID tenancy.ID, lines []purchasecommand.JudgedLine) ([]purchasecommand.LineVerdict, error) {
	asked := make([]receiving.ReceiptLine, 0, len(lines))
	for _, l := range lines {
		asked = append(asked, receiving.ReceiptLine{LineNo: l.LineNo, ProductID: product.ID(l.ProductID), BatchNumber: l.BatchNumber,
			ManufactureDate: l.ManufactureDate, ExpiryDate: l.ExpiryDate, ManufacturerName: l.ManufacturerName,
			ManufacturingLicenceNumber: l.ManufacturingLicenceNumber, MRPPaise: l.MRPPaise, LandedRatePaise: l.LandedRatePaise, Quantity: l.Quantity})
	}
	got, err := b.Query.Handle(ctx, inventoryquery.JudgeReceiptQuery{TenantID: tenantID, Lines: asked})
	if err != nil {
		return nil, err
	}
	out := make([]purchasecommand.LineVerdict, 0, len(got))
	for _, v := range got {
		out = append(out, purchasecommand.LineVerdict{LineNo: v.LineNo, Warnings: v.Warnings, Code: v.Code, Field: v.Field, FieldCode: v.FieldCode})
	}
	return out, nil
}

// PurchaseQuarantine binds Purchase's questions about a batch (units held in quarantine, batches
// re-batched into it) to Inventory's reads; the units go back to the maker by Inventory's own answer to the note.
type PurchaseQuarantine struct {
	Query   inventoryquery.GetBatchHandler
	Sources inventoryquery.RebatchSourcesHandler
}

var _ purchasecommand.QuarantineReader = PurchaseQuarantine{}

// RebatchedFrom answers the batches whose units were re-batched into batchID, latest first.
func (b PurchaseQuarantine) RebatchedFrom(ctx context.Context, tenantID tenancy.ID, batchID string) ([]string, error) {
	return b.Sources.Handle(ctx, inventoryquery.RebatchSourcesQuery{TenantID: tenantID, BatchID: batchID})
}

// Quarantined answers the units the batch holds in quarantine, or Purchase's batch-not-found.
func (b PurchaseQuarantine) Quarantined(ctx context.Context, tenantID tenancy.ID, batchID string) (int64, error) {
	v, err := b.Query.Handle(ctx, inventoryquery.GetBatchQuery{TenantID: tenantID, BatchID: batch.ID(batchID)})
	if errors.Is(err, batch.ErrNotFound) {
		return 0, fmt.Errorf("%w: %w", purchasecommand.ErrBatchNotFound, err)
	}
	if err != nil {
		return 0, err
	}
	return v.QuantityQuarantined, nil
}
