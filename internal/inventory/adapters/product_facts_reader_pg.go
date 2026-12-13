package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// ProductFactsReader reads what other modules ask of products by id (name, HSN, rate set, active), under
// the company's RLS and in the caller's transaction when there is one. It satisfies
// [query.ProductFactsReader] and [query.ProductNamesReader].
type ProductFactsReader struct {
	q  *db.Queries
	tx *pg.Transactor
}

var (
	_ query.ProductFactsReader = (*ProductFactsReader)(nil)
	_ query.ProductNamesReader = (*ProductFactsReader)(nil)
)

// NewProductFactsReader wires the reader.
func NewProductFactsReader(pool *pgxpool.Pool, tx *pg.Transactor) *ProductFactsReader {
	return &ProductFactsReader{q: db.New(pool), tx: tx}
}

// ProductFacts answers the facts of the company's products among ids; an id that is not a product of the
// company (or not a UUID) is absent.
func (r *ProductFactsReader) ProductFacts(ctx context.Context, tenantID tenant.ID, ids []string) ([]query.ProductFact, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	var out []query.ProductFact
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListProductFacts(ctx, db.ListProductFactsParams{TenantID: tid, Ids: uuidsOf(ids)})
		if qerr != nil {
			return fmt.Errorf("product facts reader: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.ProductFact{ProductID: uuid.UUID(row.ID.Bytes).String(), Name: row.Name, HSN: derefText(row.HsnCode),
				GSTRateBps: derefInt32(row.GstRateBps), GSTRateSet: row.GstRateBps != nil, Active: row.IsActive})
		}
		return nil
	})
	return out, err
}

// ProductNames answers the names of the company's products among ids.
func (r *ProductFactsReader) ProductNames(ctx context.Context, tenantID tenant.ID, ids []string) ([]query.ProductName, error) {
	facts, err := r.ProductFacts(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]query.ProductName, 0, len(facts))
	for _, f := range facts {
		out = append(out, query.ProductName{ProductID: f.ProductID, Name: f.Name, Active: f.Active})
	}
	return out, nil
}

// uuidsOf is the ids that are UUIDs: any other cannot be a product of ours.
func uuidsOf[T ~string](ids []T) []pgtype.UUID {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, s := range ids {
		if u, err := uuid.Parse(string(s)); err == nil {
			out = append(out, pgconv.PgUUID(u))
		}
	}
	return out
}
