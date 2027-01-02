package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

// StockCountReader is the pgx/sqlc-backed [query.StockCountReader].
type StockCountReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockCountReader wires the reader.
func NewStockCountReader(pool *pgxpool.Pool, tx *pg.Transactor) *StockCountReader {
	return &StockCountReader{tx: tx, q: db.New(pool)}
}

var _ query.StockCountReader = (*StockCountReader)(nil)

// Get returns one count with its lines, or [stockcount.ErrNotFound].
func (r *StockCountReader) Get(ctx context.Context, tenantID tenancy.ID, id stockcount.ID) (query.StockCountView, error) {
	var out query.StockCountView
	cid, tid, err := parseStockCountKey(tenantID, id)
	if err != nil {
		return out, err
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, qerr := q.GetStockCountView(ctx, db.GetStockCountViewParams{TenantID: tid, ID: cid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return stockcount.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("stock count reader: get: %w", qerr)
		}
		out = stockCountView(row)
		// shortcut: every line in one answer (at most stockcount.MaxLines), page them if a count page gets slow
		lines, qerr := q.ListStockCountLineViews(ctx, db.ListStockCountLineViewsParams{TenantID: tid, CountID: cid})
		if qerr != nil {
			return fmt.Errorf("stock count reader: lines: %w", qerr)
		}
		out.Lines = make([]query.StockCountLineView, len(lines))
		for i, l := range lines {
			v := query.StockCountLineView{
				BatchID: pgconv.UUIDFromPg(l.BatchID).String(), ExpiryDate: pgconv.TimeFromPgDate(l.ExpiryDate),
				ProductID: pgconv.UUIDFromPg(l.ProductID).String(), ProductName: l.ProductName, SKU: l.Sku,
				OnHand: l.QuantityOnHand, SystemQty: l.SystemQty, Counted: l.CountedQty,
			}
			if l.BatchNumber != nil {
				v.BatchNumber = *l.BatchNumber
			}
			out.Lines[i] = v
		}
		return nil
	})
	return out, err
}

// List returns counts without lines, newest first; state "" is every state.
func (r *StockCountReader) List(ctx context.Context, tenantID tenancy.ID, state stockcount.State, cursor pagination.Cursor, limit int) ([]query.StockCountView, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("stock count reader: %w", err)
	}
	at, id := pagination.FirstPageSortValue(), uuid.Max
	if cursor.ID != "" {
		if id, err = uuid.Parse(cursor.ID); err != nil {
			return nil, fmt.Errorf("stock count reader: cursor id: %w", err)
		}
		at = cursor.SortValue
	}
	var out []query.StockCountView
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListStockCountViews(ctx, db.ListStockCountViewsParams{
			TenantID: tid, State: string(state), CursorAt: pgconv.PgRequiredTimestamp(at), CursorID: pgconv.PgUUID(id),
			Limit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
		})
		if qerr != nil {
			return fmt.Errorf("stock count reader: list: %w", qerr)
		}
		out = make([]query.StockCountView, len(rows))
		for i, row := range rows {
			out[i] = stockCountView(db.GetStockCountViewRow(row))
		}
		return nil
	})
	return out, err
}

func stockCountView(row db.GetStockCountViewRow) query.StockCountView {
	return query.StockCountView{
		ID: pgconv.UUIDFromPg(row.ID).String(), State: row.State,
		StartedBy: countMember(row.StartedByMembershipID).String(), StartedAt: pgconv.TimeFromPg(row.StartedAt),
		SubmittedBy: countMember(row.SubmittedByMembershipID).String(), SubmittedAt: pgconv.TimeFromPg(row.SubmittedAt),
		PostedBy: countMember(row.PostedByMembershipID).String(), PostedAt: pgconv.TimeFromPg(row.PostedAt),
		CancelledBy: countMember(row.CancelledByMembershipID).String(), CancelledAt: pgconv.TimeFromPg(row.CancelledAt),
		ReturnReason: row.ReturnReason, Version: row.Version, LineCount: row.LineCount, CountedCount: row.CountedCount, DifferenceCount: row.DifferenceCount,
		Reversible: row.Reversible,
	}
}
