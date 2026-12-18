package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// RecordPaymentCommand records money paid back on an order (kind refund). Money received by hand is a receipt
// (RecordReceipt) and a full payment is a cheque's clearance: payment.New refuses both here (payment.ErrInvalid).
// Append-only — no order transition.
type RecordPaymentCommand struct {
	TenantID          tenant.ID
	OrderID           order.ID
	Kind              string
	Method            string
	AmountPaise       int64
	ExternalReference string
	Notes             string
	// PaidOn is the civil day the refund was paid (a date; zero = now). It is stored as the payment's received_at: now when the day is the
	// company's business day today, else that business day's start in the company's offset.
	PaidOn               time.Time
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
	clock        businessClock
	newPaymentID func() payment.ID
}

// NewRecordPaymentHandler wires the handler. orders answers two questions only: does the order exist in the caller's
// tenant, and whose is it (an order's customer never changes, so the read takes no lock); onOrder reads, under the
// money lock, what a refund is capped at.
func NewRecordPaymentHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, payments payment.Repository, onOrder OrderMoneyReader,
	now func() time.Time, terms InvoiceTermsReader, newPaymentID func() payment.ID) RecordPaymentHandler {
	if uow == nil || money == nil || onOrder == nil || terms == nil {
		panic("command: NewRecordPaymentHandler needs the unit of work, the money lock, the order money and the terms")
	}
	if now == nil {
		panic("NewRecordPaymentHandler requires a clock")
	}
	return RecordPaymentHandler{uow: uow, money: money, orders: orders, payments: payments, onOrder: onOrder, now: now, clock: newBusinessClock(terms, now), newPaymentID: newPaymentID}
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
	o, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	received := h.now().UTC()
	var offset int
	if !cmd.PaidOn.IsZero() {
		// the refund's day: not after the company's business day (the rule of a receipt cancel's refund day)
		today, off, err := h.clock.businessDay(ctx, cmd.TenantID)
		if err != nil {
			return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
		}
		if fieldcheck.CalendarDate(cmd.PaidOn).After(today) {
			return RecordPaymentResult{}, &FieldError{Field: "paid_on", Reason: "date_in_future", Err: ErrFutureDate}
		}
		offset = off
		if day := fieldcheck.CalendarDate(cmd.PaidOn); day.Before(today) {
			received = expiry.DayStart(day, off) // the day's start where the company is, never 00:00 UTC (the day before, west of UTC)
		}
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
			if err := h.withinRefundCap(ctx, cmd.TenantID, cmd.OrderID, p.AmountPaise(), cmd.PaidOn, offset); err != nil {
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
func (h RecordPaymentHandler) withinRefundCap(ctx context.Context, tid tenant.ID, orderID order.ID, amount int64, paidOn time.Time, offset int) error {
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
	// a refund is never dated before the newest of the money it pays back came in (the rule of a receipt cancel's refund)
	if !paidOn.IsZero() && fieldcheck.CalendarDate(paidOn).Before(newestMoneyOn(facts, offset)) {
		return &FieldError{Field: "paid_on", Reason: "before_money", Err: ErrRefundBeforeMoney}
	}
	return nil
}

// refundCap is what may be refunded on an order ([order.RefundableOf]). An invoice whose receivable has not opened yet
// has no balance to judge it by: receivable.ErrOpening (F4, try again in a moment).
func refundCap(f order.MoneyFacts) (int64, error) {
	if f.Invoiced && !f.ReceivableOpen {
		return 0, fmt.Errorf("%w: the order's invoice", receivable.ErrOpening)
	}
	credit, net := order.RefundableOf(f)
	return credit + net, nil
}
