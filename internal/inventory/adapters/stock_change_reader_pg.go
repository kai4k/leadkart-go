package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
)

// StockChangeReader is the pgx/sqlc-backed [query.StockChangeReader].
type StockChangeReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockChangeReader wires the reader.
func NewStockChangeReader(pool *pgxpool.Pool, tx *pg.Transactor) *StockChangeReader {
	return &StockChangeReader{tx: tx, q: db.New(pool)}
}

var _ query.StockChangeReader = (*StockChangeReader)(nil)

// Get returns one request, or [stockchange.ErrNotFound].
func (r *StockChangeReader) Get(ctx context.Context, tenantID tenancy.ID, id stockchange.ID) (query.StockChangeView, error) {
	var out query.StockChangeView
	rid, tid, err := parseStockChangeKey(tenantID, id)
	if err != nil {
		return out, err
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetStockChangeView(ctx, db.GetStockChangeViewParams{TenantID: tid, ID: rid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return stockchange.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("stock change reader: get: %w", qerr)
		}
		out = stockChangeView(row)
		return nil
	})
	return out, err
}

// RebatchSources returns the batches whose units were re-batched into batchID, latest first.
func (r *StockChangeReader) RebatchSources(ctx context.Context, tenantID tenancy.ID, batchID string) ([]string, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("stock change reader: %w", err)
	}
	bid, err := pgconv.ParseUUID("batch id", batchID)
	if err != nil {
		return nil, fmt.Errorf("stock change reader: %w", err)
	}
	var out []string
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListRebatchSources(ctx, db.ListRebatchSourcesParams{TenantID: tid, BatchID: bid})
		if qerr != nil {
			return fmt.Errorf("stock change reader: rebatch sources: %w", qerr)
		}
		for _, id := range rows {
			out = append(out, pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	return out, err
}

// Queue returns pending requests caller did not make, oldest first.
func (r *StockChangeReader) Queue(ctx context.Context, tenantID tenancy.ID, caller string, cursor pagination.Cursor, limit int) ([]query.StockChangeView, error) {
	return r.page(ctx, tenantID, caller, cursor, time.Unix(0, 0), uuid.Nil, func(ctx context.Context, q *db.Queries, k stockChangeKeyset) ([]query.StockChangeView, error) {
		rows, err := q.ListStockChangeQueue(ctx, db.ListStockChangeQueueParams{
			TenantID: k.tenant, Caller: k.caller, CursorAt: k.at, CursorID: k.id,
			Limit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
		})
		out := make([]query.StockChangeView, 0, len(rows))
		for _, row := range rows {
			out = append(out, stockChangeView(db.GetStockChangeViewRow(row)))
		}
		return out, err
	})
}

// Mine returns caller's requests, newest first; state "" is every state.
func (r *StockChangeReader) Mine(ctx context.Context, tenantID tenancy.ID, caller string, state stockchange.State, cursor pagination.Cursor, limit int) ([]query.StockChangeView, error) {
	return r.page(ctx, tenantID, caller, cursor, pagination.FirstPageSortValue(), uuid.Max, func(ctx context.Context, q *db.Queries, k stockChangeKeyset) ([]query.StockChangeView, error) {
		rows, err := q.ListMyStockChanges(ctx, db.ListMyStockChangesParams{
			TenantID: k.tenant, Caller: k.caller, State: string(state), CursorAt: k.at, CursorID: k.id,
			Limit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
		})
		out := make([]query.StockChangeView, 0, len(rows))
		for _, row := range rows {
			out = append(out, stockChangeView(db.GetStockChangeViewRow(row)))
		}
		return out, err
	})
}

type stockChangeKeyset struct {
	tenant, caller, id pgtype.UUID
	at                 pgtype.Timestamptz
}

func (r *StockChangeReader) page(ctx context.Context, tenantID tenancy.ID, caller string, cursor pagination.Cursor, firstAt time.Time, firstID uuid.UUID,
	list func(context.Context, *db.Queries, stockChangeKeyset) ([]query.StockChangeView, error),
) ([]query.StockChangeView, error) {
	var (
		k   stockChangeKeyset
		err error
	)
	if k.tenant, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
		return nil, fmt.Errorf("stock change reader: %w", err)
	}
	if k.caller, err = pgconv.ParseUUID("caller", caller); err != nil {
		return nil, fmt.Errorf("stock change reader: %w", err)
	}
	if cursor.ID != "" {
		if firstID, err = uuid.Parse(cursor.ID); err != nil {
			return nil, fmt.Errorf("stock change reader: cursor id: %w", err)
		}
		firstAt = cursor.SortValue
	}
	k.at, k.id = pgconv.PgRequiredTimestamp(firstAt), pgconv.PgUUID(firstID)
	var out []query.StockChangeView
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var lerr error
		out, lerr = list(ctx, r.q.WithTx(tx), k)
		if lerr != nil {
			return fmt.Errorf("stock change reader: list: %w", lerr)
		}
		return nil
	})
	return out, err
}

func stockChangeView(row db.GetStockChangeViewRow) query.StockChangeView {
	v := query.StockChangeView{
		ID: pgconv.UUIDFromPg(row.ID).String(), State: row.State, Type: row.Type, Direction: row.Direction,
		Quantity: row.Quantity, Reason: row.Reason,
		RequestedBy: pgconv.UUIDFromPg(row.RequestedByMembershipID).String(), RequestedAt: row.RequestedAt.Time,
		DecisionReason: row.DecisionReason, Version: row.Version,
		BatchID: pgconv.UUIDFromPg(row.BatchID).String(), ExpiryDate: pgconv.TimeFromPgDate(row.ExpiryDate),
		ProductID: pgconv.UUIDFromPg(row.ProductID).String(), ProductName: row.ProductName, SKU: row.Sku,
		Reversible: row.Reversible,
	}
	if row.MovementID.Valid {
		v.MovementID = pgconv.UUIDFromPg(row.MovementID).String()
	}
	if row.OriginalID.Valid {
		v.Reverses = &query.ReversedMovementView{
			MovementID: pgconv.UUIDFromPg(row.OriginalID).String(), Type: *row.OriginalType,
			Quantity: *row.OriginalQuantity, OccurredAt: row.OriginalOccurredAt.Time,
		}
	}
	if row.DecidedByMembershipID.Valid {
		v.DecidedBy, v.DecidedAt = pgconv.UUIDFromPg(row.DecidedByMembershipID).String(), row.DecidedAt.Time
	}
	if row.BatchNumber != nil {
		v.BatchNumber = *row.BatchNumber
	}
	if row.TargetBatchID.Valid {
		v.TargetBatchID, v.TargetExpiryDate = pgconv.UUIDFromPg(row.TargetBatchID).String(), pgconv.TimeFromPgDate(row.TargetExpiryDate)
		if row.TargetBatchNumber != nil {
			v.TargetBatchNumber = *row.TargetBatchNumber
		}
	}
	if row.PurchasePricePaise != nil {
		value := *row.PurchasePricePaise * row.Quantity
		v.ValueAtCostPaise = &value
	}
	return v
}
