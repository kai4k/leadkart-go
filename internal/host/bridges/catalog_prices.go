package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// CatalogPrices binds Orders' pricing port (every price on a quotation line comes from the product
// master) to Inventory's product-price read.
type CatalogPrices struct {
	Prices inventoryquery.ProductPricesHandler
}

// CatalogPrices answers Orders' question from Inventory's read. A missing GST rate stays missing
// (GSTRateSet false), never a 0% rate: Orders refuses to quote it.
func (b CatalogPrices) CatalogPrices(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]quotation.CatalogPrice, error) {
	got, err := b.Prices.Handle(ctx, inventoryquery.ProductPricesQuery{TenantID: tenantID, ProductIDs: productIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[string]quotation.CatalogPrice, len(got))
	for id, p := range got {
		out[id] = quotation.CatalogPrice{
			ProductID: p.ProductID, SKU: p.SKU, Name: p.Name, Active: p.Active,
			MrpPaise: p.MrpPaise, DefaultSaleRatePaise: p.DefaultSaleRatePaise,
			MRPMissing: p.MRPMissing, MRPMissingBatch: quotation.BatchRef{ID: p.MRPMissingBatch.ID, Number: p.MRPMissingBatch.Number},
			GstRateBps: p.GstRateBps, GSTRateSet: p.GSTRateSet, HSN: p.HSN, Schedule: p.Schedule,
		}
	}
	return out, nil
}

// ProductSKUs binds Orders' SKU lookup to Inventory's products.
type ProductSKUs struct{ Products product.Repository }

// ProductIDsBySKU answers the ids of the products holding the SKUs.
func (b ProductSKUs) ProductIDsBySKU(ctx context.Context, tenantID tenancy.ID, skus []string) (map[string]string, error) {
	got, err := b.Products.ListIDsBySKU(ctx, tenantID, skus)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(got))
	for sku, id := range got {
		out[sku] = string(id)
	}
	return out, nil
}
