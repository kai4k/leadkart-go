package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxPricedProducts bounds one price read (a quotation's distinct products).
const MaxPricedProducts = 200

// ProductPrice is what the product master says one product sells for.
type ProductPrice struct {
	ProductID string
	SKU       string
	Name      string
	Active    bool
	// MrpPaise is the MRP of the newest live batch; 0 when the product has none.
	MrpPaise             int64
	DefaultSaleRatePaise int64
	GstRateBps           int32
}

// ProductPriceReader reads the prices of a set of products in one statement.
type ProductPriceReader interface {
	ProductPrices(ctx context.Context, tenantID tenant.ID, ids []string) ([]ProductPrice, error)
}

// ProductPricesHandler answers Orders' pricing question: the composition root binds Orders'
// catalogue port to it, so every price on a quotation line comes from the product master.
type ProductPricesHandler struct {
	reader ProductPriceReader
}

// NewProductPricesHandler wires the handler.
func NewProductPricesHandler(reader ProductPriceReader) ProductPricesHandler {
	if reader == nil {
		panic("query: NewProductPricesHandler reader required")
	}
	return ProductPricesHandler{reader: reader}
}

// ProductPricesQuery names the products to price.
type ProductPricesQuery struct {
	TenantID   tenant.ID
	ProductIDs []string
}

// Handle returns the price of each product the company has; an unknown id is absent.
func (h ProductPricesHandler) Handle(ctx context.Context, q ProductPricesQuery) (map[string]ProductPrice, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("product prices: tenant id required")
	}
	if len(q.ProductIDs) > MaxPricedProducts {
		return nil, fmt.Errorf("product prices: at most %d products (got %d)", MaxPricedProducts, len(q.ProductIDs))
	}
	out := make(map[string]ProductPrice, len(q.ProductIDs))
	if len(q.ProductIDs) == 0 {
		return out, nil
	}
	rows, err := h.reader.ProductPrices(ctx, q.TenantID, q.ProductIDs)
	if err != nil {
		return nil, fmt.Errorf("product prices: %w", err)
	}
	for _, p := range rows {
		out[p.ProductID] = p
	}
	return out, nil
}
