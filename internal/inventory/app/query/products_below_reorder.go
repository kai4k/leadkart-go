package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxBelowReorder bounds one low-stock read.
const MaxBelowReorder = 200

// LowStockProduct is an active product under its reorder level, sellable units only.
type LowStockProduct struct {
	ProductID    string
	ProductName  string
	OnHand       int64
	ReorderLevel int64
}

// ProductsBelowReorderReader lists the active products under their reorder level on today, counting
// sellable units only (on hand less quarantined, expiry not before the company's sellable bound); the
// lowest stock first, at most limit. It is the read the Home's low-stock alert makes, so the two agree.
type ProductsBelowReorderReader interface {
	ProductsBelowReorder(ctx context.Context, tenantID tenant.ID, today time.Time, limit int) ([]LowStockProduct, error)
}

// ProductsBelowReorderHandler answers Purchase's reorder question from the one low-stock read.
type ProductsBelowReorderHandler struct {
	reader ProductsBelowReorderReader
}

// NewProductsBelowReorderHandler wires the handler.
func NewProductsBelowReorderHandler(reader ProductsBelowReorderReader) ProductsBelowReorderHandler {
	if reader == nil {
		panic("query: NewProductsBelowReorderHandler reader required")
	}
	return ProductsBelowReorderHandler{reader: reader}
}

// ProductsBelowReorderQuery asks for at most Limit products on the company's Today.
type ProductsBelowReorderQuery struct {
	TenantID tenant.ID
	Today    time.Time
	Limit    int
}

// Handle lists the products under their reorder level.
func (h ProductsBelowReorderHandler) Handle(ctx context.Context, q ProductsBelowReorderQuery) ([]LowStockProduct, error) {
	if q.TenantID == "" {
		return nil, errors.New("products below reorder: tenant id required")
	}
	if q.Limit < 1 || q.Limit > MaxBelowReorder {
		return nil, fmt.Errorf("products below reorder: limit must be 1 to %d", MaxBelowReorder)
	}
	out, err := h.reader.ProductsBelowReorder(ctx, q.TenantID, q.Today, q.Limit)
	if err != nil {
		return nil, fmt.Errorf("products below reorder: %w", err)
	}
	return out, nil
}
