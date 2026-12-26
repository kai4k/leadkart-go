package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// OrderLeadReader is the pgx/sqlc-backed [query.OrderLeadReader]: one bounded primary-key read in
// a tenant transaction.
type OrderLeadReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ query.OrderLeadReader = (*OrderLeadReader)(nil)

// NewOrderLeadReader wires the reader.
func NewOrderLeadReader(pool *pgxpool.Pool, tx *pg.Transactor) *OrderLeadReader {
	return &OrderLeadReader{tx: tx, q: db.New(pool)}
}

// LeadOfOrder satisfies [query.OrderLeadReader].
func (r *OrderLeadReader) LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (query.LeadOfOrderResult, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return query.LeadOfOrderResult{}, fmt.Errorf("orders lead of order: parse tenant id %q: %w", tenantID, err)
	}
	oid, err := uuid.Parse(orderID)
	if err != nil {
		return query.LeadOfOrderResult{}, fmt.Errorf("orders lead of order: parse order id %q: %w", orderID, err)
	}
	var out query.LeadOfOrderResult
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).OrderLeadByID(ctx, db.OrderLeadByIDParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(oid)})
		if qerr != nil {
			return fmt.Errorf("orders lead of order: query: %w", qerr)
		}
		if len(rows) == 1 {
			out = query.LeadOfOrderResult{LeadID: id(rows[0].CustomerLeadID), Found: true,
				State: rows[0].State, GoodsReturned: rows[0].GoodsReturned}
		}
		return nil
	})
	if err != nil {
		return query.LeadOfOrderResult{}, err
	}
	return out, nil
}
