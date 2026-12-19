package adapters

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// StockFacts writes inventory.product_stock_facts, the per-product projection the medicines list
// sorts and filters on.
//
// Tenant-scoped via TxScopeTenant: every write opens its tx with WithinTxPgxTenant and the explicit
// tenant id, so RLS filters rows by the app.tenant_id GUC.
type StockFacts struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockFacts wires the writer.
func NewStockFacts(pool *pgxpool.Pool, tx *pg.Transactor) *StockFacts {
	if pool == nil || tx == nil {
		panic("adapters: NewStockFacts pool and transactor required")
	}
	return &StockFacts{tx: tx, q: db.New(pool)}
}

// Recompute writes the facts of the named products, and of the products of the named batches, from the
// live batches. Running it again writes the same facts.
func (s *StockFacts) Recompute(ctx context.Context, tenantID tenant.ID, productIDs []product.ID, batchIDs []batch.ID) error {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("stock facts: %w", err)
	}
	ids := make([]pgtype.UUID, 0, len(productIDs))
	for _, id := range productIDs {
		u, err := pgconv.ParseUUID("product id", id.String())
		if err != nil {
			return fmt.Errorf("stock facts: %w", err)
		}
		ids = append(ids, u)
	}
	batches := make([]pgtype.UUID, 0, len(batchIDs))
	for _, id := range batchIDs {
		u, err := pgconv.ParseUUID("batch id", id.String())
		if err != nil {
			return fmt.Errorf("stock facts: %w", err)
		}
		batches = append(batches, u)
	}
	err = s.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		all := slices.Clone(ids)
		if len(batches) > 0 {
			of, err := q.ListProductIDsOfBatches(ctx, db.ListProductIDsOfBatchesParams{TenantID: tid, BatchIds: batches})
			if err != nil {
				return fmt.Errorf("products of the batches: %w", err)
			}
			all = append(all, of...)
		}
		slices.SortFunc(all, func(a, b pgtype.UUID) int { return bytes.Compare(a.Bytes[:], b.Bytes[:]) })
		all = slices.Compact(all)
		if err := q.LockProductStockFacts(ctx, all); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		return q.RecomputeProductStockFacts(ctx, db.RecomputeProductStockFactsParams{TenantID: tid, ProductIds: all})
	})
	if err != nil {
		return fmt.Errorf("stock facts: recompute: %w", err)
	}
	return nil
}
