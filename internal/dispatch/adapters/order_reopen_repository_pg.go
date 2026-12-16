package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// errReopenNeedsTx is a reopen record read or written outside a transaction: its callers hold the order's note lock
// ([OrderNotesLocker]) for the transaction, and a read outside it would decide on facts the lock no longer guards.
var errReopenNeedsTx = errors.New("order reopen repo: needs the caller's transaction (read and written under the order's note lock)")

// OrderReopenRepository is the pgx/sqlc-backed [consignmentnote.ReopenRepository] over dispatch.order_reopens. Each call
// joins the caller's transaction (required), in which the caller took the order's note lock first.
type OrderReopenRepository struct {
	q *db.Queries
}

// NewOrderReopenRepository wires the repository. Its queries run on the caller's transaction only.
func NewOrderReopenRepository(pool *pgxpool.Pool) *OrderReopenRepository {
	return &OrderReopenRepository{q: db.New(pool)}
}

var _ consignmentnote.ReopenRepository = (*OrderReopenRepository)(nil)

// Add records a reopen at reopenedAt, keeping the later of it and the one recorded.
func (r *OrderReopenRepository) Add(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID, reopenedAt time.Time, by membership.ID) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errReopenNeedsTx
	}
	author, err := pgconv.ParseUUID("reopened by", by.String())
	if err != nil {
		return fmt.Errorf("order reopen repo: %w", err)
	}
	key, err := orderKeyOf(tenantID, orderID)
	if err != nil {
		return fmt.Errorf("order reopen repo: %w", err)
	}
	if err := r.q.WithTx(tx).UpsertOrderReopen(ctx, db.UpsertOrderReopenParams{TenantID: key.tenantID, OrderID: key.orderID,
		ReopenedAt: pgconv.PgRequiredTimestamp(reopenedAt), CreatedByMembershipID: author}); err != nil {
		return fmt.Errorf("order reopen repo: record: %w", err)
	}
	return nil
}

// GetByOrderID returns the order's latest reopen (false: never reopened).
func (r *OrderReopenRepository) GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID) (time.Time, bool, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return time.Time{}, false, errReopenNeedsTx
	}
	key, err := orderKeyOf(tenantID, orderID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("order reopen repo: %w", err)
	}
	at, err := r.q.WithTx(tx).GetOrderReopen(ctx, db.GetOrderReopenParams{TenantID: key.tenantID, OrderID: key.orderID})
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

// orderKeyOf parses the company and order ids.
func orderKeyOf(tenantID tenant.ID, orderID consignmentnote.OrderID) (orderKey, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return orderKey{}, err
	}
	oid, err := pgconv.ParseUUID("order id", orderID.String())
	if err != nil {
		return orderKey{}, err
	}
	return orderKey{tenantID: tid, orderID: oid}, nil
}
