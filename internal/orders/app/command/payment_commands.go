package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// ErrTokenPaymentRoute is returned when POST /payments is asked for a token
// receipt: a token must advance the order, which only the token-payment
// command does.
var ErrTokenPaymentRoute = errors.New("orders record_payment: token payments go through the token-payment route")

// RecordPaymentCommand records a balance / full / refund receipt against an
// order (the token receipt has its own command that also advances the order),
// or against an opening receivable (ruling 17: openings take payments).
// Append-only — no order transition.
type RecordPaymentCommand struct {
	TenantID tenant.ID
	// OrderID or OpeningReceivableID names what the receipt pays: exactly one.
	OrderID              order.ID
	OpeningReceivableID  openingreceivable.ID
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

// RecordPaymentHandler records a payment receipt.
type RecordPaymentHandler struct {
	orders       order.Repository
	openings     openingreceivable.Repository
	payments     payment.Repository
	now          func() time.Time
	newPaymentID func() payment.ID
}

// NewRecordPaymentHandler wires the handler. orders and openings answer one question only:
// does the order (or the opening receivable) exist in the caller's tenant.
func NewRecordPaymentHandler(orders order.Repository, openings openingreceivable.Repository, payments payment.Repository, now func() time.Time, newPaymentID func() payment.ID) RecordPaymentHandler {
	if now == nil {
		panic("NewRecordPaymentHandler requires a clock")
	}
	return RecordPaymentHandler{orders: orders, openings: openings, payments: payments, now: now, newPaymentID: newPaymentID}
}

// Handle records the payment, returning [payment.ErrAlreadyExistsForExternalReference]
// on a duplicate external reference (webhook idempotency), [order.ErrNotFound]
// when the order does not exist in the tenant, and [openingreceivable.ErrNotFound]
// when the opening receivable does not, [openingreceivable.ErrOnAccount] when it is an on-account
// receipt (it takes no payment): the read answers the typed 404 before the
// insert (the foreign keys are only the last guard). An order or an opening is
// never deleted, so the read needs no lock and no shared transaction with the insert.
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
	if err := h.requireTarget(ctx, cmd); err != nil {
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
		OpeningReceivableID:  cmd.OpeningReceivableID,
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
	if err := h.payments.Add(ctx, p); err != nil {
		return RecordPaymentResult{}, fmt.Errorf("orders record_payment: %w", err)
	}
	return RecordPaymentResult{PaymentID: p.ID()}, nil
}

// requireTarget reads what the receipt pays: the order, or the opening receivable. Naming both or
// neither is the payment's own refusal ([payment.ErrInvalid]), so it is left to the aggregate. An
// on-account receipt takes no payment ([openingreceivable.ErrOnAccount]).
func (h RecordPaymentHandler) requireTarget(ctx context.Context, cmd RecordPaymentCommand) error {
	switch {
	case (cmd.OrderID == "") == (cmd.OpeningReceivableID == ""):
		return nil
	case cmd.OpeningReceivableID != "":
		o, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningReceivableID)
		if err != nil {
			return err
		}
		return o.CanTakePayment() // never an on-account receipt
	default:
		_, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
		return err
	}
}
