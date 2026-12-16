package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// The receipt-cancel saga (ADR 0086; one aggregate per transaction, owner 2026-12-15): a token receipt is cancelled on
// the money side under the customer's money lock ([CancelReceiptHandler]), with the person's choice for its order; the
// order applies the choice in its own transaction, by orders.receipt_cancelled.v1, and records how it ended in its
// decision ledger ([receipteffect.Repository]) in that transaction. Nothing retries a failed step and no other choice is
// made for the person: they see it and act on the order themselves.

// ApplyReceiptCancelCommand is a receipt's cancel reaching the order it was earmarked to
// (orders.receipt_cancelled.v1 with an order_id).
type ApplyReceiptCancelCommand struct {
	TenantID  tenant.ID
	OrderID   order.ID
	ReceiptID receipt.ID
	// Reason is the receipt cancel's; a cancel of the order names it ("token receipt cancelled: <reason>").
	Reason string
	// By is the membership the step moves the order with (the event's by_membership_id: an operator's session membership
	// included, F8); OperatorPersonID is LeadKart's operator person who cancelled, else "" (the order cancel's author).
	By               membership.ID
	OperatorPersonID string
	// ForOrder is the person's word to the order: the choice and, for cancel_order, its money fields and the money they
	// were shown.
	ForOrder receipt.ForOrder
}

// ApplyReceiptCancelHandler is the order's step of a receipt cancel, under the order's row lock (O), and for
// cancel_order then the customer's money lock (O then P, rule R1: the money check and the cancel are one step against
// every money writer). It acts only while the order's token ref names the receipt, and once: the outcome is written to
// the ledger beside the order's change, and a redelivery finds it.
//
//   - no choice (the token applied, released, or held past packed, F10): the ref to the cancelled receipt is cleared;
//   - back_to_quotation: [order.Order.ReturnToQuotation] (a confirmed or packed order asks for its stock release);
//   - keep: [order.Order.KeepWithoutToken] (any live order past its token goes on without it);
//   - cancel_order: the money on the order besides the receipt and the cheques in hand for it are read again under O and
//     P; changed from what the person was shown, the step fails (money_changed) and the order is not cancelled; else
//     the order is cancelled with the person's money choice and refund instruction (Task 10's settlement moves the
//     money).
//
// A choice the order can no longer take, or one made on a state the order has since left in a way that changes it
// ([movedSince]: e.g. back_to_quotation chosen on confirmed, the order packed since), fails (order_moved_on, with the
// order's state). A failed step takes only the cancelled receipt off the order, the part every offered choice shares
// ([dropToken]: token_paid goes back to quotation_approved, any other state drops the ref); nothing is chosen for the
// person.
type ApplyReceiptCancelHandler struct {
	uow          pg.UnitOfWork
	orders       order.Repository
	effects      receipteffect.Repository
	money        MoneyLocker
	onOrder      OrderMoneyReader
	now          func() time.Time
	newRequestID func() string
}

// NewApplyReceiptCancelHandler wires the handler. Every dependency is required; newRequestID mints the stock release
// request of an order sent back to quotation.
func NewApplyReceiptCancelHandler(uow pg.UnitOfWork, orders order.Repository, effects receipteffect.Repository, money MoneyLocker,
	onOrder OrderMoneyReader, now func() time.Time, newRequestID func() string) ApplyReceiptCancelHandler {
	if uow == nil || orders == nil || effects == nil || money == nil || onOrder == nil || now == nil || newRequestID == nil {
		panic("command: NewApplyReceiptCancelHandler needs the unit of work, the orders, the effects, the money lock, the order money, a clock and a request id factory")
	}
	return ApplyReceiptCancelHandler{uow: uow, orders: orders, effects: effects, money: money, onOrder: onOrder, now: now, newRequestID: newRequestID}
}

// Handle applies the choice under the order's lock and records the outcome in the same transaction. A command without
// its company, order, receipt or actor is [order.ErrInvalid] (a malformed event); an order that is not there is
// order.ErrNotFound. A failed step is a recorded outcome and returns nil (ADR 0086 §2).
func (h ApplyReceiptCancelHandler) Handle(ctx context.Context, cmd ApplyReceiptCancelCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" || cmd.ReceiptID == "" {
		return fmt.Errorf("orders apply_receipt_cancel: %w: the company, the order and the receipt are required", order.ErrInvalid)
	}
	if err := fieldcheck.UUID(order.ErrInvalid, "by_membership_id", cmd.By.String()); err != nil {
		return fmt.Errorf("orders apply_receipt_cancel: %w", err)
	}
	ref := order.TokenRef{Kind: order.TokenReceipt, ID: cmd.ReceiptID.String()}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			_, err := h.effects.GetByID(ctx, cmd.TenantID, receipteffect.ID(cmd.ReceiptID))
			switch {
			case err == nil:
				return false, nil // a redelivery: the step ran and is recorded
			case !errors.Is(err, receipteffect.ErrNotFound):
				return false, fmt.Errorf("read the step's outcome: %w", err)
			}
			if held, ok := o.TokenRef(); !ok || held != ref {
				return false, nil // the order does not name the receipt: nothing of it to change
			}
			now := h.now().UTC()
			reason, err := h.apply(ctx, cmd, o, ref, now)
			if err != nil {
				return false, err
			}
			return true, h.record(ctx, cmd, o, reason, now)
		})
	})
	if err != nil {
		return fmt.Errorf("orders apply_receipt_cancel: %w", err)
	}
	return nil
}

// apply applies the choice to o and returns why it failed, or "" when it was applied. A failed choice takes only the
// cancelled receipt off the order ([dropToken]).
func (h ApplyReceiptCancelHandler) apply(ctx context.Context, cmd ApplyReceiptCancelCommand, o *order.Order, ref order.TokenRef,
	now time.Time) (receipteffect.Reason, error) {
	if movedSince(cmd.ForOrder, o.State()) {
		return receipteffect.ReasonOrderMovedOn, dropToken(o, ref, cmd.By, now)
	}
	var (
		applied bool
		err     error
	)
	switch cmd.ForOrder.Choice {
	case receipt.OrderNoChoice:
		applied = o.ClearToken(ref)
	case receipt.OrderBackToQuotation:
		applied, err = o.ReturnToQuotation(ref, h.newRequestID(), cmd.By, now)
	case receipt.OrderKeep:
		applied = o.KeepWithoutToken(ref)
	case receipt.OrderCancel:
		return h.cancelOrder(ctx, cmd, o, ref, now)
	default:
		return "", fmt.Errorf("%w: order choice %q", order.ErrInvalid, cmd.ForOrder.Choice)
	}
	if err != nil || applied {
		return "", err
	}
	return receipteffect.ReasonOrderMovedOn, dropToken(o, ref, cmd.By, now)
}

// movedSince reports whether the order has moved, since the person chose on it (the event's order_state_seen), in a way
// that changes what the choice means. back_to_quotation and cancel_order act on the order as it was (a confirmed order
// sent back releases its stock, a packed one is also un-packed; a cancel frees what the order holds then), so any other
// state is another choice. keep means the same on every live order past its token ([order.Order.KeepWithoutToken]
// decides). An event without the state seen (the field is optional) is left to the order's own guards.
func movedSince(f receipt.ForOrder, now order.State) bool {
	switch f.Choice {
	case receipt.OrderBackToQuotation, receipt.OrderCancel:
		return f.OrderStateSeen != "" && f.OrderStateSeen != now
	}
	return false
}

// dropToken takes the cancelled receipt off the order and chooses nothing for the person: it does only what every
// choice the order offers shares. A token_paid order (offered back to quotation or cancel, both of which leave
// token_paid) goes back to quotation_approved, as when the money that paid its token is returned
// ([order.Order.ReopenToken]: it holds no stock); any other order only drops its ref ([order.Order.ClearToken]). The
// order never keeps a token that is gone.
func dropToken(o *order.Order, ref order.TokenRef, by membership.ID, now time.Time) error {
	if o.State() == order.StateTokenPaid {
		_, err := o.ReopenToken(ref, by, now)
		return err
	}
	o.ClearToken(ref)
	return nil
}

// cancelOrder cancels the order as the person chose, under the order's lock and then the customer's money lock, when the
// order may still be cancelled for its token (token_paid, confirmed or packed) and the money on it besides the receipt
// is what they were shown, with no cheque in hand for it. Otherwise the step fails (order_moved_on, money_changed) and
// only the cancelled receipt comes off the order ([dropToken]).
func (h ApplyReceiptCancelHandler) cancelOrder(ctx context.Context, cmd ApplyReceiptCancelCommand, o *order.Order, ref order.TokenRef,
	now time.Time) (receipteffect.Reason, error) {
	switch o.State() {
	case order.StateTokenPaid, order.StateConfirmed, order.StatePacked:
	default:
		return receipteffect.ReasonOrderMovedOn, dropToken(o, ref, cmd.By, now)
	}
	if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
		return "", fmt.Errorf("lock the customer's money: %w", err)
	}
	cheques, err := h.onOrder.ListChequesInHandForOrder(ctx, cmd.TenantID, o.ID().String())
	if err != nil {
		return "", fmt.Errorf("read the order's cheques in hand: %w", err)
	}
	facts, err := h.onOrder.GetOrderMoneyFacts(ctx, cmd.TenantID, o.ID().String(), cmd.ReceiptID.String())
	if err != nil {
		return "", fmt.Errorf("read the money on the order: %w", err)
	}
	f := cmd.ForOrder
	besides := order.FreedMoney(facts)
	if len(cheques) > 0 || besides != f.MoneySeenPaise || order.CheckMoneyChoice(besides, f.Money, f.Refund) != nil {
		return receipteffect.ReasonMoneyChanged, dropToken(o, ref, cmd.By, now) // the person decided on other money
	}
	return "", o.Cancel("token receipt cancelled: "+cmd.Reason, f.Money, f.Refund, cmd.By, cmd.OperatorPersonID, now)
}

// record writes the step's outcome beside the order's change: applied, or failed with reason and the order's state.
func (h ApplyReceiptCancelHandler) record(ctx context.Context, cmd ApplyReceiptCancelCommand, o *order.Order, reason receipteffect.Reason,
	now time.Time) error {
	in := receipteffect.NewInput{TenantID: cmd.TenantID, ReceiptID: receipteffect.ID(cmd.ReceiptID), OrderID: o.ID().String(),
		Status: receipteffect.Applied, Reason: reason, OrderState: o.State(), By: cmd.By, At: now}
	if reason != "" {
		in.Status = receipteffect.Failed
	}
	e, err := receipteffect.New(in)
	if err != nil {
		return err
	}
	if err := h.effects.Add(ctx, e); err != nil {
		return fmt.Errorf("record the step's outcome: %w", err)
	}
	return nil
}
