package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// A cheque token is an order transaction reacting to the money (one aggregate per transaction, owner 2026-12-15):
// the clearance writes a full payment and orders.order_paid_by_cheque.v1, and the order takes the line as its token
// here; a bounce after clearance writes a cheque_return and orders.cheque_payment_returned.v1, and the order gives the
// token back here. Each holds the order row only (O) and waits for nothing else.

// TakeChequeTokenCommand is a cleared cheque line an order may take as its token: PaymentID is the full payment the
// line wrote, on presentation Presentation of cheque ChequeID; By cleared it.
type TakeChequeTokenCommand struct {
	TenantID     tenant.ID
	OrderID      order.ID
	PaymentID    payment.ID
	ChequeID     string
	Presentation int
	By           membership.ID
}

// TakeChequeTokenHandler moves an order waiting for its token (quotation_approved) to token_paid on a cleared cheque
// line, the line's payment as its ref. Any other order is left alone: past its token the line is a balance payment, and
// a cancelled order takes no token.
type TakeChequeTokenHandler struct {
	uow      pg.UnitOfWork
	orders   order.Repository
	payments payment.Repository
	now      func() time.Time
}

// NewTakeChequeTokenHandler wires the handler.
func NewTakeChequeTokenHandler(uow pg.UnitOfWork, orders order.Repository, payments payment.Repository, now func() time.Time) TakeChequeTokenHandler {
	if uow == nil || orders == nil || payments == nil || now == nil {
		panic("command: NewTakeChequeTokenHandler requires every dependency")
	}
	return TakeChequeTokenHandler{uow: uow, orders: orders, payments: payments, now: now}
}

// Handle takes the token under the order's lock. The paid and the returned events reach different handlers with no
// order between them, so the bounce may have been handled first (it found no ref and did nothing): under the lock the
// order's payments are read (same schema, no money lock, nothing waits), and a cheque_return of the same cheque and
// presentation makes this a no-op. A redelivery finds the order token_paid and is a no-op too.
func (h TakeChequeTokenHandler) Handle(ctx context.Context, cmd TakeChequeTokenCommand) error {
	ref := order.TokenRef{Kind: order.TokenChequePayment, ID: cmd.PaymentID.String()}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			if o.State() != order.StateQuotationApproved {
				return false, nil
			}
			paid, err := h.payments.ListByOrder(ctx, cmd.TenantID, cmd.OrderID)
			if err != nil {
				return false, fmt.Errorf("read the order's payments: %w", err)
			}
			if slices.ContainsFunc(paid, func(p *payment.Payment) bool {
				return p.Kind() == payment.KindChequeReturn && p.ChequeID() == cmd.ChequeID && p.ChequePresentation() == cmd.Presentation
			}) {
				return false, nil // the line was taken back before the order saw it
			}
			return true, o.RecordToken(ref, cmd.By, h.now().UTC())
		})
	})
	if err != nil {
		return fmt.Errorf("orders take_cheque_token: %w", err)
	}
	return nil
}

// ReturnChequeTokenCommand is a cleared cheque line taken back: PaymentID is the CLEARED payment the cheque_return
// reverses; By recorded the bounce.
type ReturnChequeTokenCommand struct {
	TenantID  tenant.ID
	OrderID   order.ID
	PaymentID payment.ID
	By        membership.ID
}

// ReturnChequeTokenHandler gives a token back when the cheque line that paid it was returned: token_paid with that
// ref → quotation_approved. An order whose token is other money, or that has moved on, is left alone.
type ReturnChequeTokenHandler struct {
	orders order.Repository
	now    func() time.Time
}

// NewReturnChequeTokenHandler wires the handler.
func NewReturnChequeTokenHandler(orders order.Repository, now func() time.Time) ReturnChequeTokenHandler {
	if orders == nil || now == nil {
		panic("command: NewReturnChequeTokenHandler requires every dependency")
	}
	return ReturnChequeTokenHandler{orders: orders, now: now}
}

// Handle reopens the token under the order's lock; any other order is a no-op.
func (h ReturnChequeTokenHandler) Handle(ctx context.Context, cmd ReturnChequeTokenCommand) error {
	ref := order.TokenRef{Kind: order.TokenChequePayment, ID: cmd.PaymentID.String()}
	if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		return o.ReopenToken(ref, cmd.By, h.now().UTC())
	}); err != nil {
		return fmt.Errorf("orders return_cheque_token: %w", err)
	}
	return nil
}
