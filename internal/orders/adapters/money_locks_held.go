// money_locks_held.go — which customers' money locks (P) the transaction on a connection has taken. A receivable
// refresh must run under its customer's money lock; asking Postgres (MoneyLockHeld reads pg_locks, which takes every
// lock-manager partition lock and copies the cluster's lock table) once per refreshed order would put that cost on
// every money write. Instead [lockCustomerCredit] records the customer here once the advisory lock is granted, and the
// refresh's check reads the record; only a customer not recorded (a lock taken outside the MoneyLocker) is asked of
// Postgres, once per transaction, and a yes is remembered.

package adapters

import (
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// heldMoneyLocksKey names the record in the connection's custom data (pgconn.PgConn.CustomData).
const heldMoneyLocksKey = "leadkart.orders.held_money_locks"

// heldMoneyLocks is the record of one transaction. A connection runs one transaction at a time, so the record lives on
// the connection and belongs to the transaction that wrote it: another transaction on the connection starts afresh.
// The advisory locks are transaction-scoped and the orders adapters open no savepoint, so a recorded lock is held until
// the transaction ends.
type heldMoneyLocks struct {
	tx    pgx.Tx              // the transaction the record belongs to
	leads map[string]struct{} // tenant id + ":" + customer lead id, LockCustomerAccount's key
}

// moneyLocksOf is the record of the transaction tx, empty when the connection's record belongs to another one.
func moneyLocksOf(tx pgx.Tx) *heldMoneyLocks {
	data := tx.Conn().PgConn().CustomData()
	h, _ := data[heldMoneyLocksKey].(*heldMoneyLocks)
	if h == nil || h.tx != tx {
		h = &heldMoneyLocks{tx: tx, leads: map[string]struct{}{}}
		data[heldMoneyLocksKey] = h
	}
	return h
}

func moneyLockKey(tenantID tenant.ID, customerLeadID string) string {
	return tenantID.String() + ":" + customerLeadID
}

func (h *heldMoneyLocks) record(tenantID tenant.ID, customerLeadID string) {
	h.leads[moneyLockKey(tenantID, customerLeadID)] = struct{}{}
}

func (h *heldMoneyLocks) holds(tenantID tenant.ID, customerLeadID string) bool {
	_, ok := h.leads[moneyLockKey(tenantID, customerLeadID)]
	return ok
}
