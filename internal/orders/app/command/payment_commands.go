package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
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
	now          func() time.Time
	newPaymentID func() payment.ID
}

// NewRecordPaymentHandler wires the handler. orders answers two questions only: does the order exist in the caller's
// tenant, and whose is it (an order's customer never changes, so the read takes no lock).
func NewRecordPaymentHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, payments payment.Repository, now func() time.Time, newPaymentID func() payment.ID) RecordPaymentHandler {
	if uow == nil || money == nil {
		panic("command: NewRecordPaymentHandler needs the unit of work and the money lock")
	}
	if now == nil {
		panic("NewRecordPaymentHandler requires a clock")
	}
	return RecordPaymentHandler{uow: uow, money: money, orders: orders, payments: payments, now: now, newPaymentID: newPaymentID}
}

// Handle records the payment, returning [payment.ErrAlreadyExistsForExternalReference]
// on a duplicate external reference (webhook idempotency) and [order.ErrNotFound]
// when the order does not exist in the tenant: the read answers the typed 404 before
// the insert (the foreign key is only the last guard). An order is never deleted and its
// customer never changes, so the read needs no lock; the insert and the receivable's recompute run
// under the customer's money lock.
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
		return h.payments.Add(ctx, p)
	}); err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	return RecordPaymentResult{PaymentID: p.ID()}, nil
}
