package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MoneyLocker is a customer's money lock (P, owner 2026-12-15): a customer's money is one aggregate under one lock. Every
// write that changes what a customer owes (a payment, a credit note, a write-off, a cheque, an invoice's receivable)
// takes P of that customer and no order row lock; an order is its own aggregate under its row lock (O). The lock rules
// (plan 2, R1-R5): a transaction holds at most one order, approval or slip row, taken before any P; a money write takes
// one P, before any money row (only the deposit slips take several, ascending, [MoneyLocker.LockMoneyOfMany]); nothing
// holding a P waits for an order row. The receivable refresh checks P is held for every customer it writes.
//
// Both methods need the unit of work on ctx and hold the lock to its end.
type MoneyLocker interface {
	// LockMoney takes the customer's money lock.
	LockMoney(ctx context.Context, tid tenant.ID, customerLeadID string) error
	// LockMoneyOfMany takes the money lock of every customer named, distinct and in ascending lead id, so two writers
	// over the same customers queue instead of deadlocking.
	LockMoneyOfMany(ctx context.Context, tid tenant.ID, customerLeadIDs []string) error
}
