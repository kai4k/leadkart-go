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

// ReturnChequeTokenHandler gives a token back when the cheque line that paid it was returned. When the order holds
// other live cheque money (a full payment of a cheque line no cheque_return reverses), that money pays the token: the
// ref moves to the oldest such payment and the order stays token_paid. Only with none does the order go back to
// quotation_approved. An order whose token is other money, or that has moved on, is left alone.
type ReturnChequeTokenHandler struct {
	uow      pg.UnitOfWork
	orders   order.Repository
	payments payment.Repository
	now      func() time.Time
}

// NewReturnChequeTokenHandler wires the handler.
func NewReturnChequeTokenHandler(uow pg.UnitOfWork, orders order.Repository, payments payment.Repository, now func() time.Time) ReturnChequeTokenHandler {
	if uow == nil || orders == nil || payments == nil || now == nil {
		panic("command: NewReturnChequeTokenHandler requires every dependency")
	}
	return ReturnChequeTokenHandler{uow: uow, orders: orders, payments: payments, now: now}
}

// Handle decides under the order's lock: the payments are read in the same transaction (no money lock, nothing waits),
// so the live money it hands the token to is the money committed before it.
func (h ReturnChequeTokenHandler) Handle(ctx context.Context, cmd ReturnChequeTokenCommand) error {
	returned := order.TokenRef{Kind: order.TokenChequePayment, ID: cmd.PaymentID.String()}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			if ref, has := o.TokenRef(); !has || ref != returned || o.State() != order.StateTokenPaid {
				return false, nil
			}
			paid, err := h.payments.ListByOrder(ctx, cmd.TenantID, cmd.OrderID)
			if err != nil {
				return false, fmt.Errorf("read the order's payments: %w", err)
			}
			now := h.now().UTC()
			if next, ok := oldestLiveChequePayment(paid, cmd.PaymentID); ok {
				return o.MoveToken(returned, order.TokenRef{Kind: order.TokenChequePayment, ID: next.String()}, cmd.By, now)
			}
			return o.ReopenToken(returned, cmd.By, now)
		})
	})
	if err != nil {
		return fmt.Errorf("orders return_cheque_token: %w", err)
	}
	return nil
}

// oldestLiveChequePayment is the order's oldest cleared cheque payment (a full payment with a cheque) that no
// cheque_return of the same cheque and presentation reverses, other than except, by its time then its id.
func oldestLiveChequePayment(paid []*payment.Payment, except payment.ID) (payment.ID, bool) {
	type line struct {
		cheque       string
		presentation int
	}
	returned := map[line]bool{}
	for _, p := range paid {
		if p.Kind() == payment.KindChequeReturn {
			returned[line{p.ChequeID(), p.ChequePresentation()}] = true
		}
	}
	var best *payment.Payment
	for _, p := range paid {
		if p.Kind() != payment.KindFull || p.ChequeID() == "" || p.ID() == except || returned[line{p.ChequeID(), p.ChequePresentation()}] {
			continue
		}
		if best == nil || p.ReceivedAt().Before(best.ReceivedAt()) || (p.ReceivedAt().Equal(best.ReceivedAt()) && p.ID() < best.ID()) {
			best = p
		}
	}
	if best == nil {
		return "", false
	}
	return best.ID(), true
}
