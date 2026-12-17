package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// MoneyLocker takes a supplier's money lock (P, owner 2026-12-15: one write = one tenant transaction in one module,
// changing one aggregate under one lock). A supplier's money is one aggregate: its payments, the credit applications
// and their reversals, its bills' paid, debited and outstanding, its debit notes' credit not yet applied and its
// opening payables' settlement. Every write that changes any of it takes the supplier's P, and only that one, as the
// first lock of its transaction; [creditSettlement] holds the rule and why it cannot deadlock. The repositories refuse
// a change of a supplier's money made without it.
//
// It needs the unit of work on ctx and holds the lock to the transaction's end.
type MoneyLocker interface {
	// LockMoney takes the supplier's money lock.
	LockMoney(ctx context.Context, tid tenant.ID, supplierID string) error
}

// TargetPartyReader reads whose each bill and opening payable a credit write names is, in one read before any of them
// is locked: a write under one supplier's money lock never locks another supplier's row ([creditSettlement], R2).
type TargetPartyReader interface {
	// TargetParties answers the supplier of each bill and each opening payable named, keyed by the id as named; one
	// that is not there (or is no id) is absent.
	TargetParties(ctx context.Context, tid tenant.ID, billIDs, openingIDs []string) (bills, openings map[string]string, err error)
}

// TargetBalanceReader reads how each bill and opening payable a payment names stands, in one read under the
// supplier's money lock and before the payment's first write ([creditSettlement.check]): their money moves only under
// that lock (R3), so the read stands until the write; each target is judged again under its row lock as it is settled.
type TargetBalanceReader interface {
	// TargetBalances answers the balance of each bill and each opening payable named, keyed by the id as named; one
	// that is not there (or is no id) is absent.
	TargetBalances(ctx context.Context, tid tenant.ID, billIDs, openingIDs []string) (bills map[string]bill.Balance, openings map[string]openingpayable.Balance, err error)
}

// TargetReader is both reads of a payment's targets before their row locks: whose each is, before the money lock
// ([TargetPartyReader]), and how each stands, under it ([TargetBalanceReader]).
type TargetReader interface {
	TargetPartyReader
	TargetBalanceReader
}
