package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// LastOrderDatesReader is the pgx/sqlc-backed [query.LastOrderDatesReader].
type LastOrderDatesReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ query.LastOrderDatesReader = (*LastOrderDatesReader)(nil)

// NewLastOrderDatesReader wires the reader.
func NewLastOrderDatesReader(pool *pgxpool.Pool, tx *pg.Transactor) *LastOrderDatesReader {
	return &LastOrderDatesReader{tx: tx, q: db.New(pool)}
}

// LastOrderDates satisfies [query.LastOrderDatesReader].
func (r *LastOrderDatesReader) LastOrderDates(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]time.Time, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders last order dates: parse tenant id %q: %w", tenantID, err)
	}
	leads := make([]pgtype.UUID, len(leadIDs))
	for i, s := range leadIDs {
		lead, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("orders last order dates: parse lead id %q: %w", s, err)
		}
		leads[i] = pgconv.PgUUID(lead)
	}
	out := map[string]time.Time{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListLastOrderDates(ctx, db.ListLastOrderDatesParams{TenantID: pgconv.PgUUID(tid), LeadIds: leads})
		if qerr != nil {
			return fmt.Errorf("orders last order dates: query: %w", qerr)
		}
		for _, row := range rows {
			out[id(row.CustomerLeadID)] = pgconv.TimeFromPg(row.LastOrderedAt)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
