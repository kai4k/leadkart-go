package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
)

// ReceiptFactsReader reads what goods receipt lines are judged against ([query.ReceiptFactsReader]),
// through [receiving.FactsOf] like the receipt step. It reads through the product and batch repositories
// in ONE tenant read transaction (a receipt of many lines is not a storm of transactions): the one the
// caller's unit of work holds, else one it opens.
type ReceiptFactsReader struct {
	uow      pg.TenantUnitOfWork
	products product.Repository
	batches  batch.Repository
}

// NewReceiptFactsReader wires the reader.
func NewReceiptFactsReader(uow pg.TenantUnitOfWork, products product.Repository, batches batch.Repository) *ReceiptFactsReader {
	return &ReceiptFactsReader{uow: uow, products: products, batches: batches}
}

var _ query.ReceiptFactsReader = (*ReceiptFactsReader)(nil)

// ReceiptFacts answers the facts of each line, in the order asked. A product that is not the company's is a
// fact (ProductFound false), not an error.
func (r *ReceiptFactsReader) ReceiptFacts(ctx context.Context, tenantID tenant.ID, lines []receiving.ReceiptLine) ([]receiving.LineFacts, error) {
	var out []receiving.LineFacts
	read := func(ctx context.Context) error {
		facts, err := r.read(ctx, tenantID, lines)
		out = facts
		return err
	}
	var err error
	if _, inTx := pg.TxFromContext(ctx); inTx {
		err = read(ctx)
	} else {
		err = r.uow.WithinTenantTx(ctx, tenantID.String(), read)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *ReceiptFactsReader) read(ctx context.Context, tenantID tenant.ID, lines []receiving.ReceiptLine) ([]receiving.LineFacts, error) {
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
		var b *batch.Batch
		if p != nil {
			got, err := r.batches.GetByProductAndNumber(ctx, tenantID, l.ProductID, l.BatchNumber)
			switch {
			case err == nil:
				b = got
			case !errors.Is(err, batch.ErrNotFound):
				return nil, fmt.Errorf("receipt facts: read batch: %w", err)
			}
		}
		out = append(out, receiving.FactsOf(p, b))
	}
	return out, nil
}
