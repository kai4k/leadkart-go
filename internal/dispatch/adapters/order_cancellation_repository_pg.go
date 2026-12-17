package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// errCancellationNeedsTx is a cancel record read or written outside a transaction: its callers hold the order's note
// lock ([OrderNotesLocker]) for the transaction, and a read outside it would decide on facts the lock no longer guards.
var errCancellationNeedsTx = errors.New("order cancellation repo: needs the caller's transaction (read and written under the order's note lock)")

// OrderCancellationRepository is the pgx/sqlc-backed [consignmentnote.CancellationRepository] over
// dispatch.order_cancellations. Each call joins the caller's transaction (required), in which the caller took the
// order's note lock first.
type OrderCancellationRepository struct {
	q *db.Queries
}

// NewOrderCancellationRepository wires the repository. Its queries run on the caller's transaction only.
func NewOrderCancellationRepository(pool *pgxpool.Pool) *OrderCancellationRepository {
	return &OrderCancellationRepository{q: db.New(pool)}
}

var _ consignmentnote.CancellationRepository = (*OrderCancellationRepository)(nil)

// Add records the order's cancel; one already recorded is kept.
func (r *OrderCancellationRepository) Add(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID, c consignmentnote.OrderCancellation) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errCancellationNeedsTx
	}
	key, err := orderKeyOf(tenantID, orderID)
	if err != nil {
		return fmt.Errorf("order cancellation repo: %w", err)
	}
	author, err := pgconv.ParseUUID("cancelled by", c.By.String())
	if err != nil {
		return fmt.Errorf("order cancellation repo: %w", err)
	}
	if err := r.q.WithTx(tx).InsertOrderCancellation(ctx, db.InsertOrderCancellationParams{TenantID: key.tenantID, OrderID: key.orderID,
		Reason: c.Reason, CancelledAt: pgconv.PgRequiredTimestamp(c.At), CreatedByMembershipID: author}); err != nil {
		return fmt.Errorf("order cancellation repo: record: %w", err)
	}
	return nil
}

// GetByOrderID returns the order's recorded cancel (false: none).
func (r *OrderCancellationRepository) GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID) (consignmentnote.OrderCancellation, bool, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return consignmentnote.OrderCancellation{}, false, errCancellationNeedsTx
	}
	key, err := orderKeyOf(tenantID, orderID)
	if err != nil {
		return consignmentnote.OrderCancellation{}, false, fmt.Errorf("order cancellation repo: %w", err)
	}
	rows, err := r.q.WithTx(tx).ListOrderCancellations(ctx, db.ListOrderCancellationsParams{TenantID: key.tenantID, OrderID: key.orderID})
	if err != nil {
		return consignmentnote.OrderCancellation{}, false, fmt.Errorf("order cancellation repo: read: %w", err)
	}
	if len(rows) == 0 {
		return consignmentnote.OrderCancellation{}, false, nil
	}
	row := rows[0]
	return consignmentnote.OrderCancellation{
		Reason: row.Reason, By: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()), At: pgconv.TimeFromPg(row.CancelledAt),
	}, true, nil
}
