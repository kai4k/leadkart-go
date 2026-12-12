package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxFactProducts bounds one facts or names read (a page of lines, a bill's products).
const MaxFactProducts = 500

// ProductFact is what another module may know of a product: its name, HSN, whether its GST rate is set and
// whether it is active.
type ProductFact struct {
	ProductID string
	Name      string
	// HSN is "" when an import left it missing.
	HSN string
	// GSTRateBps is the product's rate in basis points; meaningful only when GSTRateSet.
	GSTRateBps int32
	// GSTRateSet is false for a product imported without a rate (GSTRateBps is then 0, not a 0% rate).
	GSTRateSet bool
	Active     bool
}

// ProductFactsReader reads the facts of products by id; an id that is not the company's is absent.
type ProductFactsReader interface {
	ProductFacts(ctx context.Context, tenantID tenant.ID, ids []string) ([]ProductFact, error)
}

// ProductFactsHandler answers the provider question of Purchase and Orders bridges: what is this product.
type ProductFactsHandler struct {
	reader ProductFactsReader
}

// NewProductFactsHandler wires the handler.
func NewProductFactsHandler(reader ProductFactsReader) ProductFactsHandler {
	if reader == nil {
		panic("query: NewProductFactsHandler reader required")
	}
	return ProductFactsHandler{reader: reader}
}

// ProductFactsQuery names the products asked about.
type ProductFactsQuery struct {
	TenantID tenant.ID
	IDs      []string
}

// Handle answers the facts of the products found, by product id.
func (h ProductFactsHandler) Handle(ctx context.Context, q ProductFactsQuery) (map[string]ProductFact, error) {
	if q.TenantID == "" {
		return nil, errors.New("product facts: tenant id required")
	}
	if len(q.IDs) > MaxFactProducts {
		return nil, fmt.Errorf("product facts: at most %d products", MaxFactProducts)
	}
	out := make(map[string]ProductFact, len(q.IDs))
	if len(q.IDs) == 0 {
		return out, nil
	}
	got, err := h.reader.ProductFacts(ctx, q.TenantID, q.IDs)
	if err != nil {
		return nil, fmt.Errorf("product facts: %w", err)
	}
	for _, f := range got {
		out[f.ProductID] = f
	}
	return out, nil
}
