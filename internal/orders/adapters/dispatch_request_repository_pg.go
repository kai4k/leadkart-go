package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// DispatchRequestRepository is the pgx/sqlc-backed [dispatchrequest.Repository]: Orders' decision
// ledger of the dispatch saga. It joins the transaction on ctx when there is one.
type DispatchRequestRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewDispatchRequestRepository wires the repository.
func NewDispatchRequestRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DispatchRequestRepository {
	return &DispatchRequestRepository{tx: tx, q: db.New(pool)}
}

var _ dispatchrequest.Repository = (*DispatchRequestRepository)(nil)

// Add inserts the request; a second Add of the attempt is [dispatchrequest.ErrAlreadyExists].
func (r *DispatchRequestRepository) Add(ctx context.Context, req *dispatchrequest.Request) error {
	params, err := insertDispatchRequestParams(req)
	if err != nil {
		return err
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, params)
	}
	return r.tx.WithinTxPgxTenant(ctx, req.TenantID().String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, params)
	})
}

func (r *DispatchRequestRepository) addOnTx(ctx context.Context, tx pgx.Tx, params db.InsertDispatchRequestParams) error {
	if err := r.q.WithTx(tx).InsertDispatchRequest(ctx, params); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation {
			return fmt.Errorf("orders repo: insert dispatch request: %w: %w", dispatchrequest.ErrAlreadyExists, err)
		}
		return fmt.Errorf("orders repo: insert dispatch request: %w", err)
	}
	return nil
}

// GetByID returns the request or [dispatchrequest.ErrNotFound].
func (r *DispatchRequestRepository) GetByID(ctx context.Context, tenantID tenant.ID, id dispatchrequest.ID) (*dispatchrequest.Request, error) {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, err
	}
	var out *dispatchrequest.Request
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetDispatchRequest(ctx, db.GetDispatchRequestParams{TenantID: tp, ID: ip})
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return dispatchrequest.ErrNotFound
			}
			return fmt.Errorf("orders repo: get dispatch request: %w", gerr)
		}
		out, gerr = dispatchRequestFromRow(row)
		return gerr
	})
	return out, err
}

// UpdateByID runs mutator against the row-locked request.
func (r *DispatchRequestRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id dispatchrequest.ID,
	mutator func(*dispatchrequest.Request) (bool, error),
) error {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, gerr := q.GetDispatchRequestForUpdate(ctx, db.GetDispatchRequestForUpdateParams{TenantID: tp, ID: ip})
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return dispatchrequest.ErrNotFound
			}
			return fmt.Errorf("orders repo: lock dispatch request: %w", gerr)
		}
		agg, gerr := dispatchRequestFromRow(db.OrdersDispatchRequest(row))
		if gerr != nil {
			return gerr
		}
		persist, merr := mutator(agg)
		if merr != nil || !persist {
			return merr
		}
		if err := q.UpdateDispatchRequest(ctx, db.UpdateDispatchRequestParams{
			TenantID: tp, ID: ip, Status: agg.Status().String(), Reason: agg.Reason().String(),
			DecidedAt: pgconv.PgTimestampPtr(agg.DecidedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(agg.UpdatedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: update dispatch request: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}

func insertDispatchRequestParams(req *dispatchrequest.Request) (db.InsertDispatchRequestParams, error) {
	tp, ip, err := tenantAndID(req.TenantID(), req.ID().String())
	if err != nil {
		return db.InsertDispatchRequestParams{}, err
	}
	op, err := pgconv.ParseUUID("order id", req.OrderID().String())
	if err != nil {
		return db.InsertDispatchRequestParams{}, err
	}
	np, err := pgconv.ParseUUID("consignment note id", req.ConsignmentNoteID())
	if err != nil {
		return db.InsertDispatchRequestParams{}, err
	}
	by, err := pgconv.ParseUUID("requested by", req.RequestedBy().String())
	if err != nil {
		return db.InsertDispatchRequestParams{}, err
	}
	items, err := json.Marshal(req.Items())
	if err != nil {
		return db.InsertDispatchRequestParams{}, fmt.Errorf("orders repo: marshal dispatch items: %w", err)
	}
	return db.InsertDispatchRequestParams{
		TenantID: tp, ID: ip, OrderID: op, ConsignmentNoteID: np, Status: req.Status().String(), Reason: req.Reason().String(),
		Items: items, CreatedByMembershipID: by, DecidedAt: pgconv.PgTimestampPtr(req.DecidedAt()),
		UpdatedAt: pgconv.PgRequiredTimestamp(req.UpdatedAt()),
	}, nil
}

func dispatchRequestFromRow(row db.OrdersDispatchRequest) (*dispatchrequest.Request, error) {
	var items []dispatchrequest.Item
	if err := json.Unmarshal(row.Items, &items); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal dispatch items: %w", err)
	}
	return dispatchrequest.UnmarshalFromDB(dispatchrequest.Snapshot{
		ID: dispatchrequest.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		OrderID: order.ID(pgconv.UUIDFromPg(row.OrderID).String()), ConsignmentNoteID: pgconv.UUIDFromPg(row.ConsignmentNoteID).String(),
		Status: dispatchrequest.Status(row.Status), Reason: dispatchrequest.Reason(row.Reason), Items: items,
		RequestedBy: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()), DecidedAt: pgconv.TimePtrFromPg(row.DecidedAt),
		UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}
