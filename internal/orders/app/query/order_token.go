package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// OrderTokenView is the money that pays an order's token, on the order read: a receipt earmarked to the order (the
// token saga) or a cleared cheque line's payment.
type OrderTokenView struct {
	// Kind is receipt or cheque_payment; ReceiptID or PaymentID names it.
	Kind      string
	ReceiptID string
	PaymentID string
	// Number is the receipt's number (RCT-0001), or the cheque's.
	Number string
	// AmountPaise is the token's money: the receipt's amount, or the cheque line's; 0 for a cheque line the bank took
	// back after it cleared (the order's ref still names it once the order moved on, but the money is gone).
	AmountPaise int64
	// Earmark is where a receipt stands with the order: pending (the order has not answered), held, applied (set against
	// the invoice) or released; "" for a cheque line.
	Earmark string
	// Applying is true while the order is invoiced and its receipt is still held: the invoice's money step applies it.
	Applying bool
	// Stalled is true when a pending receipt, or an application, has waited longer than [messaging.SagaStallAfter]
	// (ADR 0086 §5: pending is visible and never timed out).
	Stalled bool
}

// TokenReceiptReadModel loads a receipt and lists the receipts still earmarked to an order (pending or held).
type TokenReceiptReadModel interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id receipt.ID) (*receipt.Receipt, error)
	ListEarmarkedByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]receipt.ID, error)
}

// OrderTokenQuery names the order.
type OrderTokenQuery struct {
	TenantID tenant.ID
	OrderID  order.ID
}

// OrderTokenHandler serves the order read's token. The caller has already read the order under its lead scope. The
// token's money is read from the receipt or the payment rows, never taken from the order's ref alone: the ref names the
// money that paid the token, not that the money is still there.
type OrderTokenHandler struct {
	orders   OrderLoader
	receipts TokenReceiptReadModel
	payments PaymentLoader
	cheques  ChequeLoader
	now      func() time.Time
}

// NewOrderTokenHandler wires the handler. Every dependency is required.
func NewOrderTokenHandler(orders OrderLoader, receipts TokenReceiptReadModel, payments PaymentLoader, cheques ChequeLoader, now func() time.Time) OrderTokenHandler {
	if orders == nil || receipts == nil || payments == nil || cheques == nil || now == nil {
		panic("query: NewOrderTokenHandler needs the orders, the receipts, the payments, the cheques and a clock")
	}
	return OrderTokenHandler{orders: orders, receipts: receipts, payments: payments, cheques: cheques, now: now}
}

// Handle returns the order's token: the money its ref names, else a receipt still waiting for the order's answer, else
// nil (no token yet, or one taken by hand, which names no money).
func (h OrderTokenHandler) Handle(ctx context.Context, q OrderTokenQuery) (*OrderTokenView, error) {
	o, err := h.orders.GetByID(ctx, q.TenantID, q.OrderID)
	if errors.Is(err, order.ErrNotFound) {
		return nil, ErrOrderNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orders order_token: %w", err)
	}
	var v *OrderTokenView
	ref, has := o.TokenRef()
	switch {
	case has && ref.Kind == order.TokenReceipt:
		v, err = h.receiptToken(ctx, q.TenantID, o, receipt.ID(ref.ID))
	case has && ref.Kind == order.TokenChequePayment:
		v, err = h.chequeToken(ctx, q.TenantID, o, payment.ID(ref.ID))
	default:
		v, err = h.waitingToken(ctx, q.TenantID, o)
	}
	if err != nil {
		return nil, fmt.Errorf("orders order_token: %w", err)
	}
	return v, nil
}

// waitingToken is the order's oldest receipt still earmarked to it (pending: the order has not answered yet), or nil.
func (h OrderTokenHandler) waitingToken(ctx context.Context, tid tenant.ID, o *order.Order) (*OrderTokenView, error) {
	ids, err := h.receipts.ListEarmarkedByOrder(ctx, tid, o.ID().String())
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return h.receiptToken(ctx, tid, o, ids[0])
}

func (h OrderTokenHandler) receiptToken(ctx context.Context, tid tenant.ID, o *order.Order, id receipt.ID) (*OrderTokenView, error) {
	r, err := h.receipts.GetByID(ctx, tid, id)
	if err != nil {
		return nil, fmt.Errorf("read the token receipt: %w", err)
	}
	now := h.now()
	applying := o.InvoiceID() != "" && r.Earmark() == receipt.EarmarkHeld
	stalled := messaging.SagaStalled(r.Earmark() == receipt.EarmarkPending, r.CreatedAt(), now)
	if applying && o.InvoicedAt() != nil {
		stalled = messaging.SagaStalled(true, *o.InvoicedAt(), now)
	}
	return &OrderTokenView{Kind: string(order.TokenReceipt), ReceiptID: r.ID().String(), Number: r.Number(), AmountPaise: r.AmountPaise(),
		Earmark: string(r.Earmark()), Applying: applying, Stalled: stalled}, nil
}

func (h OrderTokenHandler) chequeToken(ctx context.Context, tid tenant.ID, o *order.Order, id payment.ID) (*OrderTokenView, error) {
	paid, err := h.payments.ListByOrder(ctx, tid, o.ID())
	if err != nil {
		return nil, fmt.Errorf("read the order's payments: %w", err)
	}
	var line *payment.Payment
	for _, p := range paid {
		if p.ID() == id {
			line = p
		}
	}
	if line == nil {
		return nil, fmt.Errorf("the token payment %s is not the order's", id)
	}
	amount := line.AmountPaise()
	for _, p := range paid {
		if p.Kind() == payment.KindChequeReturn && p.ChequeID() == line.ChequeID() && p.ChequePresentation() == line.ChequePresentation() {
			amount = 0 // the bank took the line back
		}
	}
	c, err := h.cheques.GetByID(ctx, tid, cheque.ID(line.ChequeID()))
	if err != nil {
		return nil, fmt.Errorf("read the token cheque: %w", err)
	}
	return &OrderTokenView{Kind: string(order.TokenChequePayment), PaymentID: id.String(), Number: c.Number(), AmountPaise: amount}, nil
}
