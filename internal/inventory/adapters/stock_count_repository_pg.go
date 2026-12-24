package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

// StockCountRepository is the pgx/sqlc-backed [stockcount.Repository].
// Tenant-scoped via TxScopeTenant.
type StockCountRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockCountRepository wires the repository.
func NewStockCountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *StockCountRepository {
	return &StockCountRepository{tx: tx, q: db.New(pool)}
}

var _ stockcount.Repository = (*StockCountRepository)(nil)

// StockedBatchIDs returns up to limit batches with stock on hand: the lines of a new count.
func (r *StockCountRepository) StockedBatchIDs(ctx context.Context, tenantID tenancy.ID, limit int) ([]batch.ID, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("stock count repo: %w", err)
	}
	var out []batch.ID
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		ids, qerr := r.q.WithTx(tx).ListStockedBatchIDs(ctx, db.ListStockedBatchIDsParams{
			TenantID: tid,
			Limit:    int32(limit), //nolint:gosec // stockcount.MaxLines + 1
		})
		if qerr != nil {
			return fmt.Errorf("stock count repo: stocked batches: %w", qerr)
		}
		out = make([]batch.ID, len(ids))
		for i, id := range ids {
			out[i] = batch.ID(pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	return out, err
}

// Add records a new count and its lines.
func (r *StockCountRepository) Add(ctx context.Context, c *stockcount.Count) error {
	s := c.Snapshot()
	id, tid, err := parseStockCountKey(s.TenantID, s.ID)
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("starter", s.StartedBy.String())
	if err != nil {
		return fmt.Errorf("stock count repo: %w", err)
	}
	batches := make([]pgtype.UUID, len(s.Lines))
	for i, l := range s.Lines {
		if batches[i], err = pgconv.ParseUUID("batch id", l.BatchID.String()); err != nil {
			return fmt.Errorf("stock count repo: %w", err)
		}
	}
	insert := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.InsertStockCount(ctx, db.InsertStockCountParams{
			ID: id, TenantID: tid, State: string(s.State), StartedByMembershipID: by, StartedAt: pgconv.PgRequiredTimestamp(s.StartedAt),
		}); err != nil {
			return err
		}
		return q.InsertStockCountLines(ctx, db.InsertStockCountLinesParams{CountID: id, TenantID: tid, BatchIds: batches})
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = insert(ctx, tx)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(s.TenantID), insert)
	}
	if isUniqueViolationOn(err, "uq_stock_count_in_progress") {
		return stockcount.ErrInProgress
	}
	if err != nil {
		return fmt.Errorf("stock count repo: add: %w", err)
	}
	return nil
}

// UpdateByID locks the count, so two changes to it serialise, then saves what fn decided.
func (r *StockCountRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id stockcount.ID, fn func(*stockcount.Count) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	})
}

func (r *StockCountRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, id stockcount.ID, fn func(*stockcount.Count) (bool, error)) error {
	cid, tid, err := parseStockCountKey(tenantID, id)
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	row, err := q.GetStockCountForUpdate(ctx, db.GetStockCountForUpdateParams{TenantID: tid, ID: cid})
	if errors.Is(err, pgx.ErrNoRows) {
		return stockcount.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("stock count repo: lock: %w", err)
	}
	tallies, err := q.ListStockCountTallies(ctx, db.ListStockCountTalliesParams{TenantID: tid, CountID: cid})
	if err != nil {
		return fmt.Errorf("stock count repo: lines: %w", err)
	}
	lines := make([]stockcount.Line, len(tallies))
	for i, l := range tallies {
		lines[i] = stockcount.Line{BatchID: batch.ID(pgconv.UUIDFromPg(l.BatchID).String())}
		if l.SystemQty != nil && l.CountedQty != nil {
			lines[i].Tally = &stockcount.Tally{SystemQty: *l.SystemQty, Counted: *l.CountedQty, CountedBy: countMember(l.CountedByMembershipID)}
		}
	}
	c := stockcount.UnmarshalCountFromDB(stockcount.Snapshot{
		ID: id, TenantID: tenantID, State: stockcount.State(row.State),
		StartedBy: countMember(row.StartedByMembershipID), StartedAt: pgconv.TimeFromPg(row.StartedAt),
		SubmittedBy: countMember(row.SubmittedByMembershipID), SubmittedAt: pgconv.TimeFromPg(row.SubmittedAt),
		PostedBy: countMember(row.PostedByMembershipID), PostedAt: pgconv.TimeFromPg(row.PostedAt),
		CancelledBy: countMember(row.CancelledByMembershipID), CancelledAt: pgconv.TimeFromPg(row.CancelledAt),
		ReturnReason: row.ReturnReason, Lines: lines,
	})
	save, err := fn(c)
	if err != nil || !save {
		return err
	}
	s := c.Snapshot()
	params := db.UpdateStockCountParams{TenantID: tid, ID: cid, State: string(s.State), ReturnReason: s.ReturnReason}
	for _, m := range []struct {
		by   memberid.ID
		at   time.Time
		byTo *pgtype.UUID
		atTo *pgtype.Timestamptz
	}{
		{s.SubmittedBy, s.SubmittedAt, &params.SubmittedByMembershipID, &params.SubmittedAt},
		{s.PostedBy, s.PostedAt, &params.PostedByMembershipID, &params.PostedAt},
		{s.CancelledBy, s.CancelledAt, &params.CancelledByMembershipID, &params.CancelledAt},
	} {
		if m.by == "" {
			continue
		}
		if *m.byTo, err = pgconv.ParseUUID("member", m.by.String()); err != nil {
			return fmt.Errorf("stock count repo: %w", err)
		}
		*m.atTo = pgconv.PgRequiredTimestamp(m.at)
	}
	if err := q.UpdateStockCount(ctx, params); err != nil {
		return fmt.Errorf("stock count repo: update: %w", err)
	}
	// shortcut: one statement per entered line (at most command.MaxCountEntries), batch it if entry gets slow
	for _, l := range c.Changed() {
		bid, err := pgconv.ParseUUID("batch id", l.BatchID.String())
		if err != nil {
			return fmt.Errorf("stock count repo: %w", err)
		}
		by, err := pgconv.ParseUUID("counter", l.Tally.CountedBy.String())
		if err != nil {
			return fmt.Errorf("stock count repo: %w", err)
		}
		if err := q.SetStockCountTally(ctx, db.SetStockCountTallyParams{
			TenantID: tid, CountID: cid, BatchID: bid, SystemQty: l.Tally.SystemQty, CountedQty: l.Tally.Counted, CountedByMembershipID: by,
		}); err != nil {
			return fmt.Errorf("stock count repo: line: %w", err)
		}
	}
	return nil
}

// countMember is "" for a column nobody has filled.
func countMember(id pgtype.UUID) memberid.ID {
	if !id.Valid {
		return ""
	}
	return memberid.ID(pgconv.UUIDFromPg(id).String())
}

func parseStockCountKey(tenantID tenancy.ID, id stockcount.ID) (cid, tid pgtype.UUID, err error) {
	if cid, err = pgconv.ParseUUID("stock count id", id.String()); err != nil {
		return cid, tid, fmt.Errorf("stock count repo: %w", err)
	}
	if tid, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
		return cid, tid, fmt.Errorf("stock count repo: %w", err)
	}
	return cid, tid, nil
}
