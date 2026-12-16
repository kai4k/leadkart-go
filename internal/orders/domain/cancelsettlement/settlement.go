// Package cancelsettlement owns the money side of an order's cancel (the cancel saga, ADR 0086 §2; apply credit spec
// "Cancelling with money on it"): the person chose, on the cancel, what the money on the order does (keep it all as an
// advance for the customer, or refund it all), and the settlement does it under the customer's money lock, by the
// order's cancelled event. Its outcome is recorded once per order: settled, with what was kept and what was refunded,
// or failed with why (a refund dated before the money came in, past the credit, or by a reference another payment
// already has). A failed settlement still reverses the invoice (the cancellation note) and releases the order's
// earmarked receipts, so their money is on account; only the money choice failed, and nothing is kept or refunded for
// it. Nothing retries a failure and nothing else is chosen for the person: they see it on the order and act by hand. A row is written once
// and never changed or deleted.
package cancelsettlement

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrInvalid is the sentinel for constructor invariant violations.
var ErrInvalid = errors.New("cancelsettlement: invalid")

// ID is the cancelled order the settlement is of (one settlement per order).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Money is what the cancel did with the money on the order.
type Money string

// The closed set; they match the CHECK of orders.order_cancel_settlements.money.
const (
	// MoneyNone — no money was on the order: nothing to keep or refund.
	MoneyNone Money = "none"
	// MoneyKeep — all of it stays with the customer as an advance (credit to apply).
	MoneyKeep Money = "keep_as_advance"
	// MoneyRefund — all of it is paid back.
	MoneyRefund Money = "refund"
)

// IsValid reports whether m is in the closed set.
func (m Money) IsValid() bool { return m == MoneyNone || m == MoneyKeep || m == MoneyRefund }

// MoneyOf is the settlement's money for the order's choice: none when the cancel named none (no money was on it).
func MoneyOf(c order.MoneyChoice) Money {
	if c == "" {
		return MoneyNone
	}
	return Money(c)
}

// Outcome is how the settlement ended.
type Outcome string

// The closed set; they match the CHECK of orders.order_cancel_settlements.outcome.
const (
	Settled Outcome = "settled"
	Failed  Outcome = "failed"
)

// FailureReason is why a settlement failed.
type FailureReason string

// The closed set; they match the CHECK of orders.order_cancel_settlements.failure_reason (F18).
const (
	// ReasonRefundDatedBeforeMoney — the refund is dated before money it pays back came in.
	ReasonRefundDatedBeforeMoney FailureReason = "refund_dated_before_money"
	// ReasonRefundExceedsCredit — the refund is more than the credit it pays back.
	ReasonRefundExceedsCredit FailureReason = "refund_exceeds_credit"
	// ReasonRefundDuplicateReference — the refund payment's reference is another payment's already (the company's
	// references are unique among its payments): one recorded between the cancel's check and the settlement.
	ReasonRefundDuplicateReference FailureReason = "refund_duplicate_reference"
)

// IsValid reports whether r is in the closed set.
func (r FailureReason) IsValid() bool {
	return r == ReasonRefundDatedBeforeMoney || r == ReasonRefundExceedsCredit || r == ReasonRefundDuplicateReference
}

// Settlement is the recorded outcome of one order's cancel settlement.
type Settlement struct {
	tenantID      tenant.ID
	orderID       ID
	money         Money
	kept          int64
	refunded      int64
	settledAt     time.Time
	outcome       Outcome
	failureReason FailureReason
	author        creditapplication.Author
}

// NewInput is the input of [New].
type NewInput struct {
	TenantID tenant.ID
	OrderID  ID
	Money    Money
	// KeptPaise is the money kept as an advance (a transfer included); RefundedPaise the money paid back.
	KeptPaise     int64
	RefundedPaise int64
	// Outcome is settled ("" too) or failed; FailureReason is a failure's, one of the closed set.
	Outcome       Outcome
	FailureReason FailureReason
	// Author is who cancelled: the member, or LeadKart's operator person inside the company's operator scope.
	Author creditapplication.Author
	At     time.Time
}

// New is the outcome, with the row's rules: a choice in the set; keep_as_advance refunds nothing, refund keeps nothing,
// none moves nothing, no amount below zero; a settled outcome gives no reason, a failed one names one of the closed set
// and moves nothing; exactly one author; the company, the order and the moment named. Anything else is [ErrInvalid].
// The moment is kept to the microsecond, as stored.
func New(in NewInput) (*Settlement, error) {
	if in.Outcome == "" {
		in.Outcome = Settled
	}
	if err := checkAmounts(in); err != nil {
		return nil, err
	}
	switch {
	case in.Outcome == Settled && in.FailureReason != "":
		return nil, fmt.Errorf("%w: a settled cancel gives no failure reason", ErrInvalid)
	case in.Outcome == Failed && !in.FailureReason.IsValid():
		return nil, fmt.Errorf("%w: failure reason %q", ErrInvalid, in.FailureReason)
	case in.Outcome != Settled && in.Outcome != Failed:
		return nil, fmt.Errorf("%w: outcome %q", ErrInvalid, in.Outcome)
	case in.Outcome == Failed && in.KeptPaise+in.RefundedPaise != 0:
		return nil, fmt.Errorf("%w: a failed settlement moves nothing", ErrInvalid)
	}
	for _, f := range [...]struct{ name, v string }{{"tenant_id", in.TenantID.String()}, {"order_id", in.OrderID.String()}} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if err := in.Author.Check(ErrInvalid); err != nil {
		return nil, err
	}
	if in.At.IsZero() {
		return nil, fmt.Errorf("%w: settled_at required", ErrInvalid)
	}
	return &Settlement{tenantID: in.TenantID, orderID: in.OrderID, money: in.Money, kept: in.KeptPaise, refunded: in.RefundedPaise,
		settledAt: in.At.UTC().Truncate(time.Microsecond), outcome: in.Outcome, failureReason: in.FailureReason, author: in.Author}, nil
}

// checkAmounts refuses a choice outside the set, an amount below zero, and an amount the choice does not move.
func checkAmounts(in NewInput) error {
	switch {
	case !in.Money.IsValid():
		return fmt.Errorf("%w: money %q", ErrInvalid, in.Money)
	case in.KeptPaise < 0 || in.RefundedPaise < 0:
		return fmt.Errorf("%w: kept %d and refunded %d are at least 0", ErrInvalid, in.KeptPaise, in.RefundedPaise)
	case in.Money == MoneyKeep && in.RefundedPaise != 0, in.Money == MoneyRefund && in.KeptPaise != 0,
		in.Money == MoneyNone && in.KeptPaise+in.RefundedPaise != 0:
		return fmt.Errorf("%w: %s keeps %d and refunds %d", ErrInvalid, in.Money, in.KeptPaise, in.RefundedPaise)
	}
	return nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	TenantID      tenant.ID
	OrderID       ID
	Money         Money
	KeptPaise     int64
	RefundedPaise int64
	SettledAt     time.Time
	Outcome       Outcome
	FailureReason FailureReason
	Author        creditapplication.Author
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Settlement {
	return &Settlement{tenantID: s.TenantID, orderID: s.OrderID, money: s.Money, kept: s.KeptPaise, refunded: s.RefundedPaise,
		settledAt: s.SettledAt, outcome: s.Outcome, failureReason: s.FailureReason, author: s.Author}
}

// TenantID returns the company.
func (s *Settlement) TenantID() tenant.ID { return s.tenantID }

// OrderID returns the cancelled order.
func (s *Settlement) OrderID() ID { return s.orderID }

// Money returns what the cancel did with the money on the order.
func (s *Settlement) Money() Money { return s.money }

// KeptPaise returns the money kept as an advance (a transfer included).
func (s *Settlement) KeptPaise() int64 { return s.kept }

// RefundedPaise returns the money paid back.
func (s *Settlement) RefundedPaise() int64 { return s.refunded }

// SettledAt returns when the settlement ran.
func (s *Settlement) SettledAt() time.Time { return s.settledAt }

// Outcome returns settled or failed.
func (s *Settlement) Outcome() Outcome { return s.outcome }

// FailureReason returns why the settlement failed, or "".
func (s *Settlement) FailureReason() FailureReason { return s.failureReason }

// Author returns who cancelled.
func (s *Settlement) Author() creditapplication.Author { return s.author }
