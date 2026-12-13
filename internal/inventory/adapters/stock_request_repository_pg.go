package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// constraintStockRequestPK is the primary key of inventory.stock_requests: the request id.
const constraintStockRequestPK = "stock_requests_pkey"

// StockRequestRepository is the pgx/sqlc-backed [stockrequest.Repository]: the decision ledger of the saga
// requests. Append-only; both methods join the surrounding unit of work (the handler's tenant transaction)
// or open a tenant transaction of their own.
type StockRequestRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewStockRequestRepository wires the repository.
func NewStockRequestRepository(pool *pgxpool.Pool, tx *pg.Transactor) *StockRequestRepository {
	return &StockRequestRepository{tx: tx, q: db.New(pool)}
}

var _ stockrequest.Repository = (*StockRequestRepository)(nil)

// Add records a decided request. [stockrequest.ErrAlreadyDecided] when its id is already decided.
func (r *StockRequestRepository) Add(ctx context.Context, req *stockrequest.Request) error {
	id, err := pgconv.ParseUUID("stock request id", req.ID().String())
	if err != nil {
		return fmt.Errorf("stock request repo: %w", err)
	}
	tid, err := pgconv.ParseUUID("tenant id", req.TenantID().String())
	if err != nil {
		return fmt.Errorf("stock request repo: %w", err)
	}
	actor, err := pgconv.ParseUUID("actor", req.Actor().String())
	if err != nil {
		return fmt.Errorf("stock request repo: %w", err)
	}
	insert := func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).InsertStockRequest(ctx, db.InsertStockRequestParams{
			ID: id, TenantID: tid, Kind: string(req.Kind()), SourceID: req.SourceID(), Outcome: string(req.Outcome()),
			Reason: string(req.Reason()), Answer: req.Answer(), CreatedByMembershipID: actor, DecidedAt: pgconv.PgRequiredTimestamp(req.DecidedAt()),
		})
	}
	// Joins the handler's tenant transaction; a call outside one opens a tenant transaction of its own.
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = r.addOnTx(ctx, tx, insert)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, req.TenantID().String(), insert)
	}
	if isUniqueViolationOn(err, constraintStockRequestPK) {
		return stockrequest.ErrAlreadyDecided
	}
	if err != nil {
		return fmt.Errorf("stock request repo: add: %w", err)
	}
	return nil
}

// addOnTx runs the insert on the transaction the unit of work opened (the helper every adapter's Add joins its
// parent through; the persistence gates look for it).
func (r *StockRequestRepository) addOnTx(ctx context.Context, tx pgx.Tx, insert func(context.Context, pgx.Tx) error) error {
	return insert(ctx, tx)
}

// GetByID returns the tenant's decided request, or [stockrequest.ErrNotFound].
func (r *StockRequestRepository) GetByID(ctx context.Context, tenantID tenant.ID, id stockrequest.ID) (*stockrequest.Request, error) {
	rid, err := pgconv.ParseUUID("stock request id", id.String())
	if err != nil {
		return nil, fmt.Errorf("stock request repo: %w", err)
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("stock request repo: %w", err)
	}
	var out *stockrequest.Request
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetStockRequest(ctx, db.GetStockRequestParams{ID: rid, TenantID: tid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return stockrequest.ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		out = stockrequest.UnmarshalFromDB(stockrequest.Snapshot{
			ID: stockrequest.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenantID, Kind: stockrequest.Kind(row.Kind), SourceID: row.SourceID,
			Outcome: stockrequest.Outcome(row.Outcome), Reason: stockrequest.Reason(row.Reason), Answer: row.Answer,
			Actor: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()), DecidedAt: row.DecidedAt.Time,
		})
		return nil
	})
	if errors.Is(err, stockrequest.ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("stock request repo: get: %w", err)
	}
	return out, nil
}
