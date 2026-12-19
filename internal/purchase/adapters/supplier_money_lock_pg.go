// supplier_money_lock_pg.go — the supplier's money lock (owner 2026-12-15): [command.MoneyLocker] over a
// transaction-scoped advisory lock, and the check every money row's update makes that its transaction holds it.

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

// requireMoneyLock answers [ErrMoneyLockNotHeld] unless tx holds the supplier's money lock. The first ask of a
// transaction for a supplier reads pg_locks (SupplierMoneyLockHeld); a lock held is held to the transaction's end, so
// the answer is remembered for the rest of the transaction ([heldMemoOf]) and pg_locks, whose read takes every
// lock-manager partition, is read once per transaction and supplier.
func requireMoneyLock(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, supplierID string) error {
	key, err := supplierMoneyKey(tenantID, supplierID)
	if err != nil {
		return err
	}
	memo := heldMemoOf(tx)
	if memo.held[key] {
		return nil
	}
	held, err := db.New(tx).SupplierMoneyLockHeld(ctx, db.SupplierMoneyLockHeldParams(key))
	if err != nil {
		return fmt.Errorf("purchase adapters: check the supplier's money lock: %w", err)
	}
	if !held {
		return fmt.Errorf("%w: supplier %s", ErrMoneyLockNotHeld, supplierID)
	}
	memo.held[key] = true
	return nil
}

// heldMemoKey names, in the connection's custom data, the money locks its current transaction was found to hold.
const heldMemoKey = "purchase.supplier_money_held"

// heldMemo is the money locks one transaction was found to hold, by (tenant, supplier).
type heldMemo struct {
	tx   pgx.Tx
	held map[db.LockSupplierMoneyParams]bool
	// materials is the companies whose packing-material lock it holds (material_lock_pg.go).
	materials map[pgtype.UUID]bool
}

// heldMemoOf is tx's memo. It lives on the transaction's connection, which runs one transaction at a time, and
// belongs to tx alone: a memo of an earlier transaction on the connection, or of another pgx.Tx on it (a savepoint,
// whose rollback releases a lock taken in it), is another tx's, so it starts afresh. (The tx on
// ctx is the one value a context may carry here, so the memo cannot ride the context.)
func heldMemoOf(tx pgx.Tx) *heldMemo {
	data := tx.Conn().PgConn().CustomData()
	if m, ok := data[heldMemoKey].(*heldMemo); ok && m.tx == tx {
		return m
	}
	m := &heldMemo{tx: tx, held: map[db.LockSupplierMoneyParams]bool{}, materials: map[pgtype.UUID]bool{}}
	data[heldMemoKey] = m
	return m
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
