package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// ReverseRefundCommand takes back a refund recorded by mistake.
type ReverseRefundCommand struct {
	TenantID  tenancy.ID
	OrderID   order.ID
	PaymentID payment.ID
	Reason    string
	By        memberid.ID
}

// ReverseRefundHandler adds the reversing payment under the customer's money lock, so the order has the money again.
type ReverseRefundHandler struct {
	uow          pg.UnitOfWork
	money        MoneyLocker
	orders       order.Repository
	payments     payment.Repository
	now          func() time.Time
	newPaymentID func() payment.ID
}

// NewReverseRefundHandler wires the handler.
func NewReverseRefundHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, payments payment.Repository,
	now func() time.Time, newPaymentID func() payment.ID) ReverseRefundHandler {
	if uow == nil || money == nil || orders == nil || payments == nil || now == nil || newPaymentID == nil {
		panic("command: NewReverseRefundHandler: every dependency is required")
	}
	return ReverseRefundHandler{uow: uow, money: money, orders: orders, payments: payments, now: now, newPaymentID: newPaymentID}
}

// Handle reverses the refund and names the reversing payment. A payment of another order is payment.ErrNotFound, any
// other kind payment.ErrNotReversible, a second reversal payment.ErrAlreadyReversed (the unique key on
// reverses_payment_id).
func (h ReverseRefundHandler) Handle(ctx context.Context, cmd ReverseRefundCommand) (payment.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders reverse_refund: tenant id required")
	}
	var id payment.ID
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		o, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		of, err := h.payments.GetByID(ctx, cmd.TenantID, cmd.PaymentID)
		if err != nil {
			return err
		}
		if of.OrderID() != cmd.OrderID {
			return payment.ErrNotFound
		}
		if of.Kind() != payment.KindRefund {
			return fmt.Errorf("%w: only a refund is reversed here", payment.ErrNotReversible)
		}
		reversal, err := payment.NewReversal(of, payment.ReversalInput{ID: h.newPaymentID(), Reason: cmd.Reason, By: cmd.By, At: h.now().UTC()})
		if err != nil {
			return err
		}
		id = reversal.ID()
		return h.payments.Add(ctx, reversal)
	})
	if err != nil {
		return "", fmt.Errorf("orders reverse_refund: %w", err)
	}
	return id, nil
}
