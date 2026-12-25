// stock_ledger_pg.go — the batches with their ledger, for the stock reports.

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
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// StockLedgerReader is the pgx/sqlc-backed [query.StockLedgerReader].
type StockLedgerReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockLedgerReader constructs a StockLedgerReader.
func NewStockLedgerReader(pool *pgxpool.Pool, tx *pg.Transactor) *StockLedgerReader {
	return &StockLedgerReader{tx: tx, q: db.New(pool)}
}

var _ query.StockLedgerReader = (*StockLedgerReader)(nil)

func movementNames(types []batch.MovementType) []string {
	out := make([]string, len(types))
	for i, t := range types {
		out[i] = string(t)
	}
	return out
}

// ReadLedger satisfies [query.StockLedgerReader].
func (r *StockLedgerReader) ReadLedger(ctx context.Context, tenantID tenancy.ID, f query.StockFilter, from, until time.Time) ([]query.StockBatch, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("stock ledger: tenant id: %w", err)
	}
	optionalID := func(s string) (pgtype.UUID, error) {
		if s == "" {
			return pgtype.UUID{}, nil
		}
		id, err := uuid.Parse(s)
		return pgconv.PgUUID(id), err
	}
	optionalDate := func(t *time.Time) pgtype.Date {
		if t == nil {
			return pgtype.Date{}
		}
		return pgconv.PgDate(*t)
	}
	p := db.StockLedgerByBatchParams{
		TenantID:      pgconv.PgUUID(tid),
		FromAt:        pgconv.PgRequiredTimestamp(from),
		UntilAt:       pgconv.PgRequiredTimestamp(until),
		ReceivedTypes: movementNames(batch.LedgerReceived),
		IssuedTypes:   movementNames(batch.LedgerIssued),
		AdjustedTypes: movementNames(batch.LedgerAdjusted),
		Manufacturer:  f.Manufacturer,
		ExpiryFrom:    optionalDate(f.ExpiryFrom),
		ExpiryTo:      optionalDate(f.ExpiryTo),
	}
	p.LedgerTypes = append(append(movementNames(batch.LedgerReceived), p.IssuedTypes...), p.AdjustedTypes...)
	if p.ProductID, err = optionalID(f.ProductID); err != nil {
		return nil, fmt.Errorf("stock ledger: product id: %w", err)
	}
	if p.ScheduleID, err = optionalID(f.ScheduleID); err != nil {
		return nil, fmt.Errorf("stock ledger: schedule id: %w", err)
	}
	var out []query.StockBatch
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).StockLedgerByBatch(ctx, p)
		if qerr != nil {
			return qerr
		}
		out = make([]query.StockBatch, len(rows))
		for i, row := range rows {
			out[i] = query.StockBatch{
				ProductID: uuid.UUID(row.ProductID.Bytes).String(), Product: row.ProductName,
				BatchID: uuid.UUID(row.BatchID.Bytes).String(), BatchNumber: row.BatchNumber, Manufacturer: row.Manufacturer,
				PurchasePricePaise: row.PurchasePricePaise, MRPPaise: row.MrpPaise,
				OnHand: row.QuantityOnHand, Quarantined: row.QuantityQuarantined,
				Opening: row.Opening, In: row.Received, Out: row.Issued, Adjusted: row.Adjusted, Moved: row.Moved,
			}
			if row.ExpiryDate.Valid {
				day := row.ExpiryDate.Time
				out[i].Expiry = &day
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("stock ledger: %w", err)
	}
	return out, nil
}
