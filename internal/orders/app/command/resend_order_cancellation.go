package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// ErrNothingPending — the step the person asked to try again is not waiting: the order is not cancelled, the settlement
// is recorded, or the receipt is not waiting for its order's answer (409 not_pending).
var ErrNothingPending = errors.New("orders: nothing is pending")

// ResendOrderCancellationCommand names the cancelled order whose settlement is asked for again.
type ResendOrderCancellationCommand struct {
	TenantID tenant.ID
	OrderID  order.ID
}

// ResendOrderCancellationHandler is "Try again" of a stalled cancellation (ADR 0086 section 5): the order sends the
// settlement's request again as the cancel kept it, under the same order, and restarts its stall clock. The settlement is
// idempotent by order (it reads its recorded outcome under the customer's money lock before any step), so a late first
// answer and this one settle once. The permission is the cancel's, checked at the HTTP edge.
type ResendOrderCancellationHandler struct {
	orders      order.Repository
	settlements cancelsettlement.Repository
	now         func() time.Time
}

// NewResendOrderCancellationHandler wires the handler; every dependency is required.
func NewResendOrderCancellationHandler(orders order.Repository, settlements cancelsettlement.Repository, now func() time.Time) ResendOrderCancellationHandler {
	if orders == nil || settlements == nil || now == nil {
		panic("command: NewResendOrderCancellationHandler requires every dependency")
	}
	return ResendOrderCancellationHandler{orders: orders, settlements: settlements, now: now}
}

// Handle sends the cancellation's request again. An order that is not there is [order.ErrNotFound]; one that is not
// cancelled, or whose settlement is recorded, is [ErrNothingPending].
func (h ResendOrderCancellationHandler) Handle(ctx context.Context, cmd ResendOrderCancellationCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders resend_order_cancellation: %w: the company and the order are required", order.ErrInvalid)
	}
	err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		if _, cancelled := o.CancelRequest(); !cancelled {
			return false, ErrNothingPending
		}
		switch _, err := h.settlements.GetByID(ctx, cmd.TenantID, cancelsettlement.ID(cmd.OrderID)); {
		case err == nil:
			return false, ErrNothingPending
		case !errors.Is(err, cancelsettlement.ErrNotFound):
			return false, err
		}
		if err := o.ResendCancellation(h.now()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("orders resend_order_cancellation: %w", err)
	}
	return nil
}

// ResendTokenReceiptCommand names the pending token receipt whose request to its order is sent again, and the member trying
// again (an operator's session membership included): the actor the order's steps then move with.
type ResendTokenReceiptCommand struct {
	TenantID  tenant.ID
	ReceiptID receipt.ID
	By        membership.ID
}

// ResendTokenReceiptHandler is "Try again" of a token the order has not answered (ADR 0086 section 5): the receipt sends its
// request again, under the customer's money lock like every write of the receipt, and restarts its stall clock. The order
// answers a receipt it already decided from its ledger, so the token is accepted or refused once. The permission is that of
// recording a receipt, checked at the HTTP edge.
type ResendTokenReceiptHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	receipts receipt.Repository
	now      func() time.Time
}

// NewResendTokenReceiptHandler wires the handler; every dependency is required.
func NewResendTokenReceiptHandler(uow pg.UnitOfWork, money MoneyLocker, receipts receipt.Repository, now func() time.Time) ResendTokenReceiptHandler {
	if uow == nil || money == nil || receipts == nil || now == nil {
		panic("command: NewResendTokenReceiptHandler requires every dependency")
	}
	return ResendTokenReceiptHandler{uow: uow, money: money, receipts: receipts, now: now}
}

// Handle sends the receipt's request again. A receipt that is not there is [receipt.ErrNotFound]; one that is not waiting
// for its order's answer (held, applied, released, cancelled, or no token at all) is [ErrNothingPending].
func (h ResendTokenReceiptHandler) Handle(ctx context.Context, cmd ResendTokenReceiptCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		r, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, r.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			if err := r.ResendToken(cmd.By, h.now()); err != nil {
				if errors.Is(err, receipt.ErrNotPending) {
					return false, ErrNothingPending
				}
				return false, err
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders resend_token_receipt: %w", err)
	}
	return nil
}

// DismissReceiptEffectCommand dismisses the failed order step of a cancelled receipt: who dismisses (the member, or LeadKart's
// operator person), and why.
type DismissReceiptEffectCommand struct {
	TenantID  tenant.ID
	ReceiptID receipt.ID
	Author    creditapplication.Author
	Reason    string
}

// DismissReceiptEffectHandler records the dismissal of a failed order step, the notice a person has seen and acted on the
// order themselves for: who, when and why (10 to 500 characters). The failed outcome stays; the order read stops listing it,
// the receipt's history still shows both. The permission is that of cancelling a receipt, checked at the HTTP edge.
type DismissReceiptEffectHandler struct {
	uow        pg.UnitOfWork
	effects    receipteffect.Repository
	dismissals receipteffect.DismissalWriter
	now        func() time.Time
}

// NewDismissReceiptEffectHandler wires the handler; every dependency is required.
func NewDismissReceiptEffectHandler(uow pg.UnitOfWork, effects receipteffect.Repository, dismissals receipteffect.DismissalWriter, now func() time.Time) DismissReceiptEffectHandler {
	if uow == nil || effects == nil || dismissals == nil || now == nil {
		panic("command: NewDismissReceiptEffectHandler requires every dependency")
	}
	return DismissReceiptEffectHandler{uow: uow, effects: effects, dismissals: dismissals, now: now}
}

// Handle dismisses the notice. A receipt with no failed step, or whose notice was dismissed already, is [ErrNothingPending];
// a reason outside 10 to 500 characters or an author that is not exactly one is [receipteffect.ErrInvalid].
func (h DismissReceiptEffectHandler) Handle(ctx context.Context, cmd DismissReceiptEffectCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		e, err := h.effects.GetByID(ctx, cmd.TenantID, receipteffect.ID(cmd.ReceiptID))
		switch {
		case errors.Is(err, receipteffect.ErrNotFound):
			return ErrNothingPending
		case err != nil:
			return err
		}
		d, err := receipteffect.Dismiss(e, receipteffect.DismissInput{By: cmd.Author, Reason: cmd.Reason, At: h.now()})
		switch {
		case errors.Is(err, receipteffect.ErrNothingToDismiss):
			return ErrNothingPending
		case err != nil:
			return err
		}
		if err := h.dismissals.Add(ctx, d); err != nil {
			if errors.Is(err, receipteffect.ErrAlreadyDismissed) {
				return ErrNothingPending
			}
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("orders dismiss_receipt_effect: %w", err)
	}
	return nil
}

// ResendReceiptCancelCommand names the cancelled receipt whose word to its order is sent again.
type ResendReceiptCancelCommand struct {
	TenantID  tenant.ID
	ReceiptID receipt.ID
}

// ResendReceiptCancelHandler is "Try again" of a receipt cancel the order has not answered (ADR 0086 section 5): the
// receipt sends its cancel's word to the order again, as the cancel kept it, under the customer's money lock like every
// write of the receipt, and restarts its stall clock. The order's step is idempotent by receipt (it reads its recorded
// outcome first), so a late first answer and this one apply once. The permission is that of cancelling a receipt, checked at
// the HTTP edge.
type ResendReceiptCancelHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	receipts receipt.Repository
	orders   order.Repository
	effects  receipteffect.Repository
	now      func() time.Time
}

// NewResendReceiptCancelHandler wires the handler; every dependency is required.
func NewResendReceiptCancelHandler(uow pg.UnitOfWork, money MoneyLocker, receipts receipt.Repository, orders order.Repository,
	effects receipteffect.Repository, now func() time.Time) ResendReceiptCancelHandler {
	if uow == nil || money == nil || receipts == nil || orders == nil || effects == nil || now == nil {
		panic("command: NewResendReceiptCancelHandler requires every dependency")
	}
	return ResendReceiptCancelHandler{uow: uow, money: money, receipts: receipts, orders: orders, effects: effects, now: now}
}

// Handle sends the cancel's word again. A receipt that is not there is [receipt.ErrNotFound]; one that is not cancelled, has
// no order, whose order step is recorded, or whose order no longer names it as its token (nothing of it left to change) is
// [ErrNothingPending].
func (h ResendReceiptCancelHandler) Handle(ctx context.Context, cmd ResendReceiptCancelCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		r, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, r.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			if err := h.waiting(ctx, r); err != nil {
				return false, err
			}
			if err := r.ResendCancel(h.now()); err != nil {
				if errors.Is(err, receipt.ErrNotPending) {
					return false, ErrNothingPending
				}
				return false, err
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders resend_receipt_cancel: %w", err)
	}
	return nil
}

// waiting is nil when r's cancel still waits for its order: cancelled with an order, no outcome recorded, and the order
// still names the receipt as its token (the list's stalled predicate).
func (h ResendReceiptCancelHandler) waiting(ctx context.Context, r *receipt.Receipt) error {
	if !r.IsCancelled() || r.OrderID() == "" {
		return ErrNothingPending
	}
	switch _, err := h.effects.GetByID(ctx, r.TenantID(), receipteffect.ID(r.ID())); {
	case err == nil:
		return ErrNothingPending
	case !errors.Is(err, receipteffect.ErrNotFound):
		return err
	}
	o, err := h.orders.GetByID(ctx, r.TenantID(), order.ID(r.OrderID()))
	if err != nil {
		return err
	}
	if ref, ok := o.TokenRef(); !ok || ref != (order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}) {
		return ErrNothingPending
	}
	return nil
}
