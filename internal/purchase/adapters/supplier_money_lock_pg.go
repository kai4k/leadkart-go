// supplier_money_lock_pg.go — the supplier's money lock (owner 2026-12-15): [command.MoneyLocker] over a
// transaction-scoped advisory lock, and the check every money row's update makes that its transaction holds it.

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// ErrMoneyLockNotHeld is a supplier's money (a bill's paid, debited or outstanding, a payment's money on account or
// its cancellation, an opening payable's settlement, a debit note's credit not yet applied) written without the
// supplier's money lock: a programming error of the writer, refused so the transaction rolls back instead of racing
// another money write of the supplier.
var ErrMoneyLockNotHeld = errors.New("purchase adapters: a supplier's money was written without the supplier's money lock")

// SupplierMoneyLock is the pgx/sqlc-backed [command.MoneyLocker].
type SupplierMoneyLock struct {
	q *db.Queries
}

// NewSupplierMoneyLock wires the lock.
func NewSupplierMoneyLock(pool *pgxpool.Pool) *SupplierMoneyLock {
	return &SupplierMoneyLock{q: db.New(pool)}
}

var _ command.MoneyLocker = (*SupplierMoneyLock)(nil)

// LockMoney satisfies [command.MoneyLocker]: the supplier's money lock for the rest of the transaction on ctx
// ([ErrNoTx] outside one: a transaction-scoped lock taken outside a transaction would end at once).
func (l *SupplierMoneyLock) LockMoney(ctx context.Context, tenantID tenant.ID, supplierID string) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	key, err := supplierMoneyKey(tenantID, supplierID)
	if err != nil {
		return err
	}
	if err := l.q.WithTx(tx).LockSupplierMoney(ctx, db.LockSupplierMoneyParams(key)); err != nil {
		return fmt.Errorf("purchase adapters: lock the supplier's money: %w", err)
	}
	return nil
}

// requireMoneyLock answers [ErrMoneyLockNotHeld] unless the transaction q runs in holds the supplier's money lock.
func requireMoneyLock(ctx context.Context, q *db.Queries, tenantID tenant.ID, supplierID string) error {
	key, err := supplierMoneyKey(tenantID, supplierID)
	if err != nil {
		return err
	}
	held, err := q.SupplierMoneyLockHeld(ctx, db.SupplierMoneyLockHeldParams(key))
	if err != nil {
		return fmt.Errorf("purchase adapters: check the supplier's money lock: %w", err)
	}
	if !held {
		return fmt.Errorf("%w: supplier %s", ErrMoneyLockNotHeld, supplierID)
	}
	return nil
}

// supplierMoneyKey is the lock's (tenant, supplier) pair as the driver's uuids.
func supplierMoneyKey(tenantID tenant.ID, supplierID string) (db.LockSupplierMoneyParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.LockSupplierMoneyParams{}, err
	}
	sid, err := pgconv.ParseUUID("supplier id", supplierID)
	if err != nil {
		return db.LockSupplierMoneyParams{}, err
	}
	return db.LockSupplierMoneyParams{TenantID: tid, SupplierID: sid}, nil
}
