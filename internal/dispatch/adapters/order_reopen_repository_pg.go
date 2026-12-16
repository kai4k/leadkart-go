package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// errReopenNeedsTx is a reopen record read or written outside a transaction: the order's note lock it takes would end
// with the statement and serialise nothing.
var errReopenNeedsTx = errors.New("order reopen repo: needs the caller's transaction (the order's note lock lasts until it ends)")

// OrderReopenRepository is the pgx/sqlc-backed [consignmentnote.ReopenRepository] over dispatch.order_reopens. Each call
// joins the caller's transaction (required) and first takes the order's note lock (a transaction-scoped advisory lock).
type OrderReopenRepository struct {
	q *db.Queries
}

// NewOrderReopenRepository wires the repository. Its queries run on the caller's transaction only.
func NewOrderReopenRepository(pool *pgxpool.Pool) *OrderReopenRepository {
	return &OrderReopenRepository{q: db.New(pool)}
}

var _ consignmentnote.ReopenRepository = (*OrderReopenRepository)(nil)

// Add records a reopen at reopenedAt, keeping the later of it and the one recorded, under the order's note lock.
func (r *OrderReopenRepository) Add(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID, reopenedAt time.Time, by membership.ID) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errReopenNeedsTx
	}
	author, err := pgconv.ParseUUID("reopened by", by.String())
	if err != nil {
		return fmt.Errorf("order reopen repo: %w", err)
	}
	q, key, err := r.locked(ctx, tx, tenantID, orderID)
	if err != nil {
		return err
	}
	if err := q.UpsertOrderReopen(ctx, db.UpsertOrderReopenParams{TenantID: key.tenantID, OrderID: key.orderID,
		ReopenedAt: pgconv.PgRequiredTimestamp(reopenedAt), CreatedByMembershipID: author}); err != nil {
		return fmt.Errorf("order reopen repo: record: %w", err)
	}
	return nil
}

// GetByOrderID returns the order's latest reopen (false: never reopened), under the order's note lock.
func (r *OrderReopenRepository) GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID) (time.Time, bool, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return time.Time{}, false, errReopenNeedsTx
	}
	q, key, err := r.locked(ctx, tx, tenantID, orderID)
	if err != nil {
		return time.Time{}, false, err
	}
	at, err := q.GetOrderReopen(ctx, db.GetOrderReopenParams{TenantID: key.tenantID, OrderID: key.orderID})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("order reopen repo: read: %w", err)
	}
	if !at.Valid {
		return time.Time{}, false, nil
	}
	return pgconv.TimeFromPg(at), true, nil
}

// orderKey is an order of a company as its columns hold it.
type orderKey struct{ tenantID, orderID pgtype.UUID }

// locked takes the order's note lock on tx and returns its queries and the order's key.
func (r *OrderReopenRepository) locked(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, orderID consignmentnote.OrderID) (*db.Queries, orderKey, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, orderKey{}, fmt.Errorf("order reopen repo: %w", err)
	}
	oid, err := pgconv.ParseUUID("order id", orderID.String())
	if err != nil {
		return nil, orderKey{}, fmt.Errorf("order reopen repo: %w", err)
	}
	q := r.q.WithTx(tx)
	// the canonical text of both ids: the lock key is the same whichever way a caller spelled them
	if err := q.LockOrderNotes(ctx, db.LockOrderNotesParams{TenantID: pgconv.UUIDFromPg(tid).String(), OrderID: pgconv.UUIDFromPg(oid).String()}); err != nil {
		return nil, orderKey{}, fmt.Errorf("order reopen repo: lock the order's notes: %w", err)
	}
	return q, orderKey{tenantID: tid, orderID: oid}, nil
}
