package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// ErrTokenPaymentRoute is returned when POST /payments is asked for a token
// receipt: a token must advance the order, which only the token-payment
// command does.
var ErrTokenPaymentRoute = errors.New("orders record_payment: token payments go through the token-payment route")

// RecordPaymentCommand records a balance / full / refund receipt against an
// order (the token receipt has its own command that also advances the order).
// Append-only — no order transition.
type RecordPaymentCommand struct {
	TenantID             tenant.ID
	OrderID              order.ID
	Kind                 string
	Method               string
	AmountPaise          int64
	ExternalReference    string
	Notes                string
	ReceivedAt           time.Time
	RecordedByMembership membership.ID
}

// RecordPaymentResult returns the new payment ID.
type RecordPaymentResult struct {
	PaymentID payment.ID
}

// RecordPaymentHandler records a payment receipt: a money write under the customer's money lock (P), never the
// order's row lock.
type RecordPaymentHandler struct {
	uow          pg.UnitOfWork
	money        MoneyLocker
	orders       order.Repository
	payments     payment.Repository
	onOrder      OrderMoneyReader
	now          func() time.Time
	newPaymentID func() payment.ID
}

// NewRecordPaymentHandler wires the handler. orders answers two questions only: does the order exist in the caller's
// tenant, and whose is it (an order's customer never changes, so the read takes no lock); onOrder reads, under the
// money lock, what a refund is capped at.
func NewRecordPaymentHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, payments payment.Repository, onOrder OrderMoneyReader,
	now func() time.Time, newPaymentID func() payment.ID) RecordPaymentHandler {
	if uow == nil || money == nil || onOrder == nil {
		panic("command: NewRecordPaymentHandler needs the unit of work, the money lock and the order money")
	}
	if now == nil {
		panic("NewRecordPaymentHandler requires a clock")
	}
	return RecordPaymentHandler{uow: uow, money: money, orders: orders, payments: payments, onOrder: onOrder, now: now, newPaymentID: newPaymentID}
}

// Handle records the payment, returning [payment.ErrAlreadyExistsForExternalReference]
// on a duplicate external reference (webhook idempotency) and [order.ErrNotFound]
// when the order does not exist in the tenant: the read answers the typed 404 before
// the insert (the foreign key is only the last guard). An order is never deleted and its
// customer never changes, so the read needs no lock; the insert and the receivable's recompute run
// under the customer's money lock. A refund is capped there ([refundCap]): more is
// creditapplication.ErrExceedsCredit (409 exceeds_credit), an invoice whose receivable has not opened yet
// receivable.ErrOpening (409 receivable_opening).
func (h RecordPaymentHandler) Handle(ctx context.Context, cmd RecordPaymentCommand) (RecordPaymentResult, error) {
	if cmd.TenantID == "" {
		return RecordPaymentResult{}, errors.New("orders record_payment: tenant id required")
	}
	if payment.Kind(cmd.Kind) == payment.KindToken {
		return RecordPaymentResult{}, ErrTokenPaymentRoute
	}
	if payment.Kind(cmd.Kind) == payment.KindChequeReturn {
		// a cheque_return is written by a cheque's bounce after clearance, never recorded by hand
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w: kind %q is written by the cheque bounce", payment.ErrInvalid, cmd.Kind)
	}
	o, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	received := cmd.ReceivedAt
	if received.IsZero() {
		received = h.now().UTC()
	}
	p, err := payment.New(payment.NewInput{
		ID:                   h.newPaymentID(),
		TenantID:             cmd.TenantID,
		OrderID:              cmd.OrderID,
		Kind:                 payment.Kind(cmd.Kind),
		Method:               payment.Method(cmd.Method),
		AmountPaise:          cmd.AmountPaise,
		ExternalReference:    cmd.ExternalReference,
		Notes:                cmd.Notes,
		ReceivedAt:           received.UTC(),
		RecordedAt:           h.now().UTC(),
		RecordedByMembership: cmd.RecordedByMembership,
	})
	if err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	if err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		if p.Kind() == payment.KindRefund {
			if err := h.withinRefundCap(ctx, cmd.TenantID, cmd.OrderID, p.AmountPaise()); err != nil {
				return err
			}
		}
		return h.payments.Add(ctx, p)
	}); err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	return RecordPaymentResult{PaymentID: p.ID()}, nil
}

// withinRefundCap refuses a refund of amount on the order past what it may pay back ([refundCap]), read under the
// customer's money lock the caller holds, so a refund and an application of one credit queue and the second sees the
// first.
func (h RecordPaymentHandler) withinRefundCap(ctx context.Context, tid tenant.ID, orderID order.ID, amount int64) error {
	facts, err := h.onOrder.GetOrderMoneyFacts(ctx, tid, orderID.String(), "")
	if err != nil {
		return fmt.Errorf("read the money on the order: %w", err)
	}
	limit, err := refundCap(facts)
	if err != nil {
		return err
	}
	if amount > limit {
		return fmt.Errorf("%w: %d paise may be refunded on the order, %d asked", creditapplication.ErrExceedsCredit, limit, amount)
	}
	return nil
}

// refundCap is what may be refunded on an order (spec "Refunds"): with an invoice, its credit not yet applied,
// max(0, −outstanding); never invoiced, its money paid, max(0, net payments) (F16). An invoice whose receivable has not
// opened yet has no balance to judge it by: receivable.ErrOpening (F4, try again in a moment).
func refundCap(f order.MoneyFacts) (int64, error) {
	switch {
	case f.Invoiced && !f.ReceivableOpen:
		return 0, fmt.Errorf("%w: the order's invoice", receivable.ErrOpening)
	case f.Invoiced:
		return max(0, -f.OutstandingPaise), nil
	}
	return max(0, f.NetPaymentsPaise), nil
}
