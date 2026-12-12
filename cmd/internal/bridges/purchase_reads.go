package bridges

import (
	"context"
	"time"

	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// PurchaseProducts binds Purchase's question (what does the catalogue say of this product) to
// Inventory's ProductFactsHandler.
type PurchaseProducts struct {
	Query inventoryquery.ProductFactsHandler
}

var _ purchasecommand.ProductFinder = PurchaseProducts{}

// Product answers the catalogue facts a document line stamps. A product imported without a rate answers
// GSTRateSet false: Purchase refuses the line (H2).
func (b PurchaseProducts) Product(ctx context.Context, tenantID tenant.ID, productID string) (purchasecommand.ItemFacts, error) {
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
func (b PurchaseLowStock) ProductsBelowReorder(ctx context.Context, tenantID tenant.ID, today time.Time, limit int) ([]purchasequery.LowStockItem, error) {
	rows, err := b.Query.Handle(ctx, inventoryquery.ProductsBelowReorderQuery{TenantID: tenantID, Today: today, Limit: limit})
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
// CompanyGSTHandler: the first two digits of the company's GSTIN.
type PurchaseCompany struct {
	Query identityquery.CompanyGSTHandler
}

var (
	_ purchasecommand.CompanyStateResolver = PurchaseCompany{}
	_ purchasequery.CompanyStateReader     = PurchaseCompany{}
)

// CompanyGST answers the company as recorded: StateCode "" when it has no GSTIN (Purchase refuses).
func (b PurchaseCompany) CompanyGST(ctx context.Context, tenantID tenant.ID) (purchasecommand.CompanyGST, error) {
	v, err := b.Query.Handle(ctx, identityquery.CompanyGSTQuery{TenantID: tenantID})
	if err != nil {
		return purchasecommand.CompanyGST{}, err
	}
	return purchasecommand.CompanyGST{ID: tenantID.String(), Name: v.Name, StateCode: v.StateCode}, nil
}

// StateCode answers the ITC-04 report's question with Purchase's own rule ([purchasecommand.CompanyGST.State]):
// a company without a GSTIN answers the missing_field problem.
func (b PurchaseCompany) StateCode(ctx context.Context, tenantID tenant.ID) (string, error) {
	c, err := b.CompanyGST(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return c.State()
}
