package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ProductMovementReader is the pgx/sqlc-backed [query.ProductMovementReader]: the ledger of a whole
// product (C-5). Tenant-scoped twice: the statement filters tenant_id and the transaction binds the
// tenant GUC so RLS holds.
type ProductMovementReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewProductMovementReader wires the reader.
func NewProductMovementReader(pool *pgxpool.Pool, tx *pg.Transactor) *ProductMovementReader {
	return &ProductMovementReader{tx: tx, q: db.New(pool)}
}

var _ query.ProductMovementReader = (*ProductMovementReader)(nil)

func parseTenantAndProduct(tenantID tenancy.ID, id product.ID) (tid, pid pgtype.UUID, err error) {
	t, err := uuid.Parse(tenantID.String())
	if err != nil {
		return tid, pid, fmt.Errorf("product ledger: parse tenant id %q: %w", tenantID, err)
	}
	p, err := uuid.Parse(id.String())
	if err != nil {
		return tid, pid, fmt.Errorf("product ledger: parse product id %q: %w", id, err)
	}
	return pgconv.PgUUID(t), pgconv.PgUUID(p), nil
}

// ProductExists satisfies [query.ProductMovementReader].
func (r *ProductMovementReader) ProductExists(ctx context.Context, tenantID tenancy.ID, id product.ID) (bool, error) {
	tid, pid, err := parseTenantAndProduct(tenantID, id)
	if err != nil {
		return false, err
	}
	var exists bool
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		exists, qerr = r.q.WithTx(tx).ProductExistsForTenant(ctx, db.ProductExistsForTenantParams{TenantID: tid, ID: pid})
		return qerr
	})
	if err != nil {
		return false, fmt.Errorf("product ledger: product exists: %w", err)
	}
	return exists, nil
}

// ListProductMovements satisfies [query.ProductMovementReader].
func (r *ProductMovementReader) ListProductMovements(ctx context.Context, tenantID tenancy.ID, id product.ID, t batch.MovementType, cursor pagination.Cursor, limit int) ([]query.ProductMovementView, error) {
	tid, pid, err := parseTenantAndProduct(tenantID, id)
	if err != nil {
		return nil, err
	}
	curAt, curID := pagination.FirstPageSortValue(), uuid.Max
	if cursor.ID != "" {
		if curID, err = uuid.Parse(cursor.ID); err != nil {
			return nil, fmt.Errorf("product ledger: parse cursor id: %w", err)
		}
		curAt = cursor.SortValue
	}
	out := []query.ProductMovementView{}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListMovementsByProductPage(ctx, db.ListMovementsByProductPageParams{
			TenantID: tid, ProductID: pid, Type: string(t),
			CursorOccurredAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID),
			RowLimit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
		})
		if qerr != nil {
			return fmt.Errorf("product ledger: list: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.ProductMovementView{
				MovementView: query.NewMovementView(rowToMovement(db.InventoryStockMovement{
					ID: row.ID, BatchID: row.BatchID, ProductID: row.ProductID, TenantID: row.TenantID, Type: row.Type,
					Quantity: row.Quantity, QuantityOnHandAfter: row.QuantityOnHandAfter, Reason: row.Reason,
					ActorMembershipID: row.ActorMembershipID, SourceReference: row.SourceReference, OccurredAt: row.OccurredAt,
					OperatorPersonID: row.OperatorPersonID, Correctable: row.Correctable, ReversesMovementID: row.ReversesMovementID,
				})),
				BatchNumber: row.BatchNumber,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
