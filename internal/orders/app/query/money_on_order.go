package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// OrderMoneyReader reads what an order's money stands at (one statement) and the cheques allocated to it not cleared
// yet. The pg adapter reads orders.orders, receivables, receipts, payments, credit applications and cheques of the one
// order, in the caller's transaction when there is one.
type OrderMoneyReader interface {
	// GetOrderMoneyFacts reads the order's money facts, leaving exceptReceiptID ("" for none) out of the earmarked
	// figures, or order.ErrNotFound.
	GetOrderMoneyFacts(ctx context.Context, tid tenant.ID, orderID, exceptReceiptID string) (order.MoneyFacts, error)
	// ListChequesInHandForOrder reads the cheques allocated to the order in hand or deposited, in id order.
	ListChequesInHandForOrder(ctx context.Context, tid tenant.ID, orderID string) ([]order.ChequeRef, error)
}

// ChequeRef is a cheque allocated to an order that has not cleared yet: its id, number, amount and status (in_hand,
// deposited).
type ChequeRef struct {
	ID          string
	Number      string
	AmountPaise int64
	Status      string
}

// MoneyOnOrderQuery asks the money the cancel of an order would free.
type MoneyOnOrderQuery struct {
	TenantID tenant.ID
	OrderID  string
}

// MoneyOnOrderHandler answers the money a cancel of an order frees (apply credit plan 2 Task 9; Task 10's order cancel
// asks it).
type MoneyOnOrderHandler struct {
	money OrderMoneyReader
}

// NewMoneyOnOrderHandler wires the handler.
func NewMoneyOnOrderHandler(money OrderMoneyReader) MoneyOnOrderHandler {
	if money == nil {
		panic("orders query: NewMoneyOnOrderHandler requires an OrderMoneyReader")
	}
	return MoneyOnOrderHandler{money: money}
}

// Handle measures the money the cancel of the order would free, in one read ([order.FreedMoney], F2): the earmarked
// receipts plus, invoiced or dispatched, what the bill took in net of what was written off; delivered with an invoice,
// an overpaid invoice's credit; with no invoice or one whose receivable has not opened, the net payments.
func (h MoneyOnOrderHandler) Handle(ctx context.Context, q MoneyOnOrderQuery) (int64, error) {
	facts, err := h.money.GetOrderMoneyFacts(ctx, q.TenantID, q.OrderID, "")
	if err != nil {
		return 0, fmt.Errorf("money on order: %w", err)
	}
	return order.FreedMoney(facts), nil
}

// ChequesInHandForOrderQuery asks the cheques allocated to an order not cleared yet.
type ChequesInHandForOrderQuery struct {
	TenantID tenant.ID
	OrderID  string
}

// ChequesInHandForOrderHandler answers the money still coming to an order: its cheques in hand or deposited (F3; an order
// cancel refuses while one is).
type ChequesInHandForOrderHandler struct {
	money OrderMoneyReader
}

// NewChequesInHandForOrderHandler wires the handler.
func NewChequesInHandForOrderHandler(money OrderMoneyReader) ChequesInHandForOrderHandler {
	if money == nil {
		panic("orders query: NewChequesInHandForOrderHandler requires an OrderMoneyReader")
	}
	return ChequesInHandForOrderHandler{money: money}
}

// Handle lists the cheques allocated to the order that are in hand or deposited, in id order.
func (h ChequesInHandForOrderHandler) Handle(ctx context.Context, q ChequesInHandForOrderQuery) ([]ChequeRef, error) {
	cheques, err := h.money.ListChequesInHandForOrder(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return nil, fmt.Errorf("cheques in hand for order: %w", err)
	}
	out := make([]ChequeRef, 0, len(cheques))
	for _, c := range cheques {
		out = append(out, ChequeRef{ID: c.ID, Number: c.Number, AmountPaise: c.AmountPaise, Status: c.Status})
	}
	return out, nil
}
