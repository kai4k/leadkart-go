package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/orderref"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// OrderNumbers is the pgx/sqlc-backed [orderref.NumberReader]: the human numbers of a page of orders in
// one read, for a module that holds only order ids (Dispatch, RW2-2). Tenant-scoped twice: the statement
// filters tenant_id and the transaction binds the tenant GUC.
type OrderNumbers struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewOrderNumbers wires the reader.
func NewOrderNumbers(pool *pgxpool.Pool, tx *pg.Transactor) *OrderNumbers {
	return &OrderNumbers{tx: tx, q: db.New(pool)}
}

var _ orderref.NumberReader = (*OrderNumbers)(nil)

// NumberDisplays satisfies [orderref.NumberReader].
func (o *OrderNumbers) NumberDisplays(ctx context.Context, tenantID tenancy.ID, orderIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(orderIDs))
	if len(orderIDs) == 0 {
		return out, nil
	}
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("orders numbers: parse tenant id %q: %w", tenantID, err)
	}
	ids := make([]pgtype.UUID, 0, len(orderIDs))
	for _, s := range orderIDs {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("orders numbers: parse order id %q: %w", s, perr)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	err = o.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := o.q.WithTx(tx).ListOrderNumbersByIDs(ctx, db.ListOrderNumbersByIDsParams{TenantID: pgconv.PgUUID(tid), OrderIds: ids})
		if qerr != nil {
			return fmt.Errorf("orders numbers: %w", qerr)
		}
		for _, r := range rows {
			out[pgconv.UUIDFromPg(r.ID).String()] = documentnumber.Format(documentnumber.KindSalesOrder, r.NumberSeq)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
