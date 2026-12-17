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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// errOrderNotesLockNeedsTx is the order's note lock asked outside a transaction: it would end with the statement and
// serialise nothing.
var errOrderNotesLockNeedsTx = errors.New("order notes lock: needs the caller's transaction (the lock lasts until it ends)")

// OrderNotesLocker is the pgx/sqlc-backed [consignmentnote.OrderNotesLocker]: a transaction-scoped advisory lock on
// (tenant, order), taken on the caller's transaction (required). It is taken before any note row lock (lock order:
// advisory, then note row).
type OrderNotesLocker struct {
	q *db.Queries
}

// NewOrderNotesLocker wires the lock. It runs on the caller's transaction only.
func NewOrderNotesLocker(pool *pgxpool.Pool) *OrderNotesLocker {
	return &OrderNotesLocker{q: db.New(pool)}
}

var _ consignmentnote.OrderNotesLocker = (*OrderNotesLocker)(nil)

// LockOrderNotes takes the order's note lock until the transaction on ctx ends.
func (l *OrderNotesLocker) LockOrderNotes(ctx context.Context, tenantID tenant.ID, orderID consignmentnote.OrderID) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errOrderNotesLockNeedsTx
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("order notes lock: %w", err)
	}
	oid, err := pgconv.ParseUUID("order id", orderID.String())
	if err != nil {
		return fmt.Errorf("order notes lock: %w", err)
	}
	// the canonical text of both ids: the lock key is the same whichever way a caller spelled them
	if err := l.q.WithTx(tx).LockOrderNotes(ctx, db.LockOrderNotesParams{TenantID: pgconv.UUIDFromPg(tid).String(), OrderID: pgconv.UUIDFromPg(oid).String()}); err != nil {
		return fmt.Errorf("order notes lock: %w", err)
	}
	return nil
}
