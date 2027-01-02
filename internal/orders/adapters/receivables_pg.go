// receivables_pg.go — the writers of the receivables projection (what customers owe, one row per invoice or opening
// receivable; migrations 20261126100016, 20261210040001). A customer's money is one aggregate under one lock (owner
// 2026-12-15): every write that changes what a customer owes (a payment, a credit note, a write-off, a cheque, an
// invoice's receivable opening) takes the customer's money lock (P, [CustomerAccountRepository.LockMoney]) and no
// order row lock, writes its document, then recomputes the row from the source rows in the same transaction. The
// refresh checks P is held for every customer it wrote ([ErrMoneyLockNotHeld] otherwise, and the transaction rolls
// back), so a writer that forgot the lock fails loudly instead of racing another writer of the same customer. The
// Home reads the projection; it never sums invoices.

package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrMoneyLockNotHeld is a receivable refresh run without the customer's money lock: a programming error of the
// writer (it must take [CustomerAccountRepository.LockMoney] first), never a caller's refusal.
var ErrMoneyLockNotHeld = errors.New("orders repo: a receivable was written without the customer's money lock")

// refreshReceivable recomputes the order's receivable after one of its documents changed (a no-op while the order has
// no invoice), in the transaction tx, under its customer's money lock.
func refreshReceivable(ctx context.Context, tx pgx.Tx, tenantID, orderID pgtype.UUID) error {
	leads, err := db.New(tx).RefreshReceivable(ctx, db.RefreshReceivableParams{TenantID: tenantID, OrderID: orderID})
	if err != nil {
		return fmt.Errorf("orders repo: refresh receivable: %w", err)
	}
	return requireMoneyLocks(ctx, tx, tenantID, leads)
}

// orderOfInvoice is the order a credit note's invoice belongs to.
func orderOfInvoice(ctx context.Context, q *db.Queries, tenantID, invoiceID pgtype.UUID) (pgtype.UUID, error) {
	id, err := q.OrderOfInvoice(ctx, db.OrderOfInvoiceParams{TenantID: tenantID, InvoiceID: invoiceID})
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("orders repo: order of invoice: %w", err)
	}
	return id, nil
}

// refreshOpeningReceivables recomputes the receivable of each named opening receivable (what applications moved kept
// as stored), in the transaction tx, under each customer's money lock. Its writer is the application of an opening's
// credit (plan 2 Task 5).
func refreshOpeningReceivables(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, ids []pgtype.UUID) error {
	leads, err := db.New(tx).RefreshOpeningReceivable(ctx, db.RefreshOpeningReceivableParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return fmt.Errorf("orders repo: refresh opening receivable: %w", err)
	}
	return requireMoneyLocks(ctx, tx, tenantID, leads)
}

// oweBounceCharges posts, once, a receivable for each customer bounce charge on the order orderID when no bill
// can carry it (the order is cancelled and was never billed), and computes it.
func oweBounceCharges(ctx context.Context, tx pgx.Tx, tenantID, orderID pgtype.UUID) error {
	ids, err := db.New(tx).InsertBounceChargeReceivables(ctx,
		db.InsertBounceChargeReceivablesParams{TenantID: tenantID, OrderID: orderID})
	if err != nil {
		return fmt.Errorf("orders repo: post bounce charge receivable: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	return refreshOpeningReceivables(ctx, tx, tenantID, ids)
}

// requireMoneyLocks answers [ErrMoneyLockNotHeld] unless the transaction tx holds the money lock of every customer
// named. A lock the MoneyLocker took is known from the transaction's record ([moneyLocksOf]); any other customer is
// asked of Postgres (MoneyLockHeld, pg_locks) and a yes is recorded, so pg_locks is read at most once per transaction
// and customer, and never on a money write that took its lock through the MoneyLocker (task 3 review I2).
func requireMoneyLocks(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, leads []pgtype.UUID) error {
	if len(leads) == 0 {
		return nil
	}
	ids := make([]string, len(leads))
	for i, l := range leads {
		ids[i] = pgconv.UUIDFromPg(l).String()
	}
	slices.Sort(ids)
	tid := pgconv.UUIDFromPg(tenantID).String()
	held := moneyLocksOf(tx)
	for _, lead := range slices.Compact(ids) {
		if held.holds(tenancy.ID(tid), lead) {
			continue
		}
		ok, err := db.New(tx).MoneyLockHeld(ctx, db.MoneyLockHeldParams{TenantID: tid, CustomerLeadID: lead})
		if err != nil {
			return fmt.Errorf("orders repo: check the money lock: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: customer %s", ErrMoneyLockNotHeld, lead)
		}
		held.record(tenancy.ID(tid), lead)
	}
	return nil
}

// RefreshReceivable satisfies [command.ReceivableRefresher]: the order's invoice receivable recomputed (an upsert) in the
// transaction on ctx ([ErrNoTx] outside one), under the customer's money lock the caller holds.
func (s *ReceivableStore) RefreshReceivable(ctx context.Context, tenantID tenancy.ID, orderID order.ID) error {
	tid, oid, err := tenantAndID(tenantID, orderID.String())
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	return refreshReceivable(ctx, tx, tid, oid)
}
