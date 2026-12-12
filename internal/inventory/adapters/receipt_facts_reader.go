package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
)

// ReceiptFactsReader reads what goods receipt lines are judged against ([query.ReceiptFactsReader]): the
// product's standing and the batch the number names. It reads through the product and batch repositories,
// which join the transaction on ctx or open a tenant read of their own.
type ReceiptFactsReader struct {
	products product.Repository
	batches  batch.Repository
}

// NewReceiptFactsReader wires the reader.
func NewReceiptFactsReader(products product.Repository, batches batch.Repository) *ReceiptFactsReader {
	return &ReceiptFactsReader{products: products, batches: batches}
}

var _ query.ReceiptFactsReader = (*ReceiptFactsReader)(nil)

// ReceiptFacts answers the facts of each line, in the order asked. A product that is not the company's is a
// fact (ProductFound false), not an error.
func (r *ReceiptFactsReader) ReceiptFacts(ctx context.Context, tenantID tenant.ID, lines []receiving.ReceiptLine) ([]receiving.LineFacts, error) {
	out := make([]receiving.LineFacts, 0, len(lines))
	products := map[product.ID]*product.Product{} // a receipt names a product on several lines
	for _, l := range lines {
		p, seen := products[l.ProductID]
		if !seen {
			got, err := r.products.GetByID(ctx, tenantID, l.ProductID)
			switch {
			case err == nil:
				p = got
			case !errors.Is(err, product.ErrNotFound):
				return nil, fmt.Errorf("receipt facts: read product: %w", err)
			}
			products[l.ProductID] = p
		}
		if p == nil {
			out = append(out, receiving.LineFacts{})
			continue
		}
		facts := receiving.LineFacts{ProductFound: true, ProductActive: p.IsActive(), ProductManufacturer: p.Manufacturer()}
		b, err := r.batches.GetByProductAndNumber(ctx, tenantID, l.ProductID, l.BatchNumber)
		switch {
		case err == nil:
			mrp, hasMRP := b.MRPPaise()
			facts.Batch = &receiving.ExistingBatch{ExpiryDate: b.ExpiryDate(), MRPPaise: mrp, HasMRP: hasMRP}
		case !errors.Is(err, batch.ErrNotFound):
			return nil, fmt.Errorf("receipt facts: read batch: %w", err)
		}
		out = append(out, facts)
	}
	return out, nil
}
