package quotationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// DefaultPrice is what [FakeCatalog] answers for a product it was not told about: MRP ₹100, list
// rate ₹90, GST 12%.
func DefaultPrice(productID string) quotation.CatalogPrice {
	return quotation.CatalogPrice{
		ProductID: productID, SKU: "SKU-1", Name: "Item", Active: true,
		MrpPaise: 10000, DefaultSaleRatePaise: 9000, GstRateBps: 500, GSTRateSet: true, HSN: "30049099",
	}
}

// FakeCatalog is an in-memory product master for the quotation handlers. Not zero-value-safe: use
// [NewFakeCatalog].
type FakeCatalog struct {
	// Prices answers a product it holds; any other product is priced at [DefaultPrice] unless
	// Strict is set, when it is not in the catalogue.
	Prices map[string]quotation.CatalogPrice
	Strict bool
	// Calls counts the reads (one per command).
	Calls int
}

// NewFakeCatalog returns a catalogue that prices every product at [DefaultPrice].
func NewFakeCatalog() *FakeCatalog {
	return &FakeCatalog{Prices: map[string]quotation.CatalogPrice{}}
}

// CatalogPrices answers the product master's prices for productIDs.
func (c *FakeCatalog) CatalogPrices(_ context.Context, _ tenant.ID, productIDs []string) (map[string]quotation.CatalogPrice, error) {
	c.Calls++
	out := make(map[string]quotation.CatalogPrice, len(productIDs))
	for _, id := range productIDs {
		if p, ok := c.Prices[id]; ok {
			out[id] = p
			continue
		}
		if !c.Strict {
			out[id] = DefaultPrice(id)
		}
	}
	return out, nil
}
