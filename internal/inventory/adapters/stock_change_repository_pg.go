package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// StockChangeRepository is the pgx/sqlc-backed [stockchange.Repository].
// Tenant-scoped via TxScopeTenant.
type StockChangeRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockChangeRepository wires the repository.
func NewStockChangeRepository(pool *pgxpool.Pool, tx *pg.Transactor) *StockChangeRepository {
	return &StockChangeRepository{tx: tx, q: db.New(pool)}
}

var _ stockchange.Repository = (*StockChangeRepository)(nil)

// Add records a new request.
func (r *StockChangeRepository) Add(ctx context.Context, c *stockchange.Change) error {
	s := c.Snapshot()
	id, tid, err := parseStockChangeKey(s.TenantID, s.ID)
	if err != nil {
		return err
	}
	bid, err := pgconv.ParseUUID("batch id", s.BatchID.String())
	if err != nil {
		return fmt.Errorf("stock change repo: %w", err)
	}
	by, err := pgconv.ParseUUID("requester", s.RequestedBy.String())
	if err != nil {
		return fmt.Errorf("stock change repo: %w", err)
	}
	var target pgtype.UUID
	if s.TargetBatchID != "" {
		if target, err = pgconv.ParseUUID("target batch id", s.TargetBatchID.String()); err != nil {
			return fmt.Errorf("stock change repo: %w", err)
		}
	}
	var reverses pgtype.UUID
	if s.ReversesMovementID != "" {
		if reverses, err = pgconv.ParseUUID("reversed movement id", s.ReversesMovementID); err != nil {
			return fmt.Errorf("stock change repo: %w", err)
		}
	}
	insert := func(ctx context.Context, tx pgx.Tx) error {
		added, ierr := r.q.WithTx(tx).InsertStockChange(ctx, db.InsertStockChangeParams{
			ID: id, TenantID: tid, BatchID: bid, Type: string(s.Type), Direction: string(s.Direction), Quantity: s.Quantity,
			Reason: s.Reason, State: string(s.State), RequestedByMembershipID: by, RequestedAt: pgconv.PgRequiredTimestamp(s.RequestedAt),
			TargetBatchID: target, ReversesMovementID: reverses,
		})
		// Only a second reversal of one movement is skipped by the insert.
		if ierr == nil && added == 0 {
			return stockmovement.ErrAlreadyReversed
		}
		return ierr
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = insert(ctx, tx)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(s.TenantID), insert)
	}
	if err != nil {
		return fmt.Errorf("stock change repo: add: %w", err)
	}
	return nil
}

// UpdateByID locks the request, so two decisions on it serialise, then saves what fn decided.
func (r *StockChangeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id stockchange.ID, fn func(*stockchange.Change) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	})
}

func (r *StockChangeRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, id stockchange.ID, fn func(*stockchange.Change) (bool, error)) error {
	rid, tid, err := parseStockChangeKey(tenantID, id)
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	row, err := q.GetStockChangeForUpdate(ctx, db.GetStockChangeForUpdateParams{TenantID: tid, ID: rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return stockchange.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("stock change repo: lock: %w", err)
	}
	snap := stockchange.Snapshot{
		ID: id, TenantID: tenantID, BatchID: batch.ID(pgconv.UUIDFromPg(row.BatchID).String()),
		Type: batch.MovementType(row.Type), Direction: batch.Direction(row.Direction), Quantity: row.Quantity,
		Reason: row.Reason, State: stockchange.State(row.State),
		RequestedBy: memberid.ID(pgconv.UUIDFromPg(row.RequestedByMembershipID).String()), RequestedAt: row.RequestedAt.Time,
		DecisionReason: row.DecisionReason,
	}
	if row.TargetBatchID.Valid {
		snap.TargetBatchID = batch.ID(pgconv.UUIDFromPg(row.TargetBatchID).String())
	}
	if row.ReversesMovementID.Valid {
		snap.ReversesMovementID = pgconv.UUIDFromPg(row.ReversesMovementID).String()
	}
	c := stockchange.UnmarshalChangeFromDB(snap)
	save, err := fn(c)
	if err != nil || !save {
		return err
	}
	s := c.Snapshot()
	by, err := pgconv.ParseUUID("decider", s.DecidedBy.String())
	if err != nil {
		return fmt.Errorf("stock change repo: %w", err)
	}
	var movement pgtype.UUID
	if s.MovementID != "" {
		if movement, err = pgconv.ParseUUID("movement id", s.MovementID); err != nil {
			return fmt.Errorf("stock change repo: %w", err)
		}
	}
	if err := q.DecideStockChange(ctx, db.DecideStockChangeParams{
		TenantID: tid, ID: rid, State: string(s.State), DecidedByMembershipID: by,
		DecidedAt: pgconv.PgRequiredTimestamp(s.DecidedAt), DecisionReason: s.DecisionReason, MovementID: movement,
	}); err != nil {
		return fmt.Errorf("stock change repo: decide: %w", err)
	}
	return nil
}

func parseStockChangeKey(tenantID tenancy.ID, id stockchange.ID) (rid, tid pgtype.UUID, err error) {
	if rid, err = pgconv.ParseUUID("stock change id", id.String()); err != nil {
		return rid, tid, fmt.Errorf("stock change repo: %w", err)
	}
	if tid, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
		return rid, tid, fmt.Errorf("stock change repo: %w", err)
	}
	return rid, tid, nil
}
