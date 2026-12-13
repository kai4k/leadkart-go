package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// ProductCategoryReader is the [query.ProductCategoryReader] over the platform reference table
// shared.product_category_gst_defaults (BRD Appendix C.5). Inventory is its one consumer, so the
// reader lives here (it was common/refdata's until the conformance L0 fix round, the hsncode
// precedent). shared.* has no RLS and no tenant: the read runs on the pool, outside any tenant
// transaction.
type ProductCategoryReader struct {
	q *db.Queries
}

// NewProductCategoryReader wires the reader.
func NewProductCategoryReader(pool *pgxpool.Pool) *ProductCategoryReader {
	return &ProductCategoryReader{q: db.New(pool)}
}

var _ query.ProductCategoryReader = (*ProductCategoryReader)(nil)

// ListProductCategories satisfies [query.ProductCategoryReader]: every category, in category order.
func (r *ProductCategoryReader) ListProductCategories(ctx context.Context) ([]query.ProductCategoryView, error) {
	rows, err := r.q.ListProductCategoryGstDefaults(ctx)
	if err != nil {
		return nil, fmt.Errorf("inventory: list product categories: %w", err)
	}
	out := make([]query.ProductCategoryView, 0, len(rows))
	for _, row := range rows {
		out = append(out, query.ProductCategoryView{Category: row.Category})
	}
	return out, nil
}
