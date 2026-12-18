package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// HeldReceiptView is a receipt earmarked to the order (pending or held) that a cancel would release.
type HeldReceiptView struct {
	ID          string
	Number      string
	AmountPaise int64
}

// HeldMoneyView is the money an order holds that a cancel decides: what it frees, the receipts earmarked to the order,
// the money choices the cancel accepts now ([order.OfferCancelMoney], the rule the cancel runs), and what blocks the
// cancel's money (a cheque in hand, an invoice whose receivable is not open) when it does.
type HeldMoneyView struct {
	AmountPaise int64
	Receipts    []HeldReceiptView
	Choices     []string
	BlockedBy   string
}

// CancelMoneyReader reads what the cancel command reads for its money check.
type CancelMoneyReader interface {
	GetOrderMoneyFacts(ctx context.Context, tid tenant.ID, orderID, exceptReceiptID string) (order.MoneyFacts, error)
	ListChequesInHandForOrder(ctx context.Context, tid tenant.ID, orderID string) ([]order.ChequeRef, error)
	// ChequeReturnedSincePaise is the cheque money the bank returned on the order after since (a transfer receipt's cancel rule).
	ChequeReturnedSincePaise(ctx context.Context, tid tenant.ID, orderID string, since time.Time) (int64, error)
}

// OrderHeldMoneyQuery is the order as the order read loaded it, and its earmarked receipts the token read already found.
type OrderHeldMoneyQuery struct {
	TenantID  tenant.ID
	Order     OrderView
	Earmarked []HeldReceiptView
}

// OrderHeldMoneyHandler serves the order read's held money. The caller has already read the order under its lead scope
// and checked the permission to see its money.
type OrderHeldMoneyHandler struct{ money CancelMoneyReader }

// NewOrderHeldMoneyHandler wires the handler. The reader is required.
func NewOrderHeldMoneyHandler(money CancelMoneyReader) OrderHeldMoneyHandler {
	if money == nil {
		panic("query: NewOrderHeldMoneyHandler needs the money reader")
	}
	return OrderHeldMoneyHandler{money: money}
}

// Handle answers the held money, nil when the order cannot be cancelled (cancelled, completed, dispatching) or holds
// nothing.
func (h OrderHeldMoneyHandler) Handle(ctx context.Context, q OrderHeldMoneyQuery) (*HeldMoneyView, error) {
	state := order.State(q.Order.State)
	if state == order.StateCancelled || state.CheckCancel() != nil {
		return nil, nil //nolint:nilnil // absent: the order holds no money a cancel decides
	}
	facts, err := h.money.GetOrderMoneyFacts(ctx, q.TenantID, q.Order.ID, "")
	if err != nil {
		return nil, fmt.Errorf("orders held money: %w", err)
	}
	cheques, err := h.money.ListChequesInHandForOrder(ctx, q.TenantID, q.Order.ID)
	if err != nil {
		return nil, fmt.Errorf("orders held money: cheques in hand: %w", err)
	}
	offer := order.OfferCancelMoney(facts, len(cheques))
	if offer.FreedPaise == 0 {
		return nil, nil //nolint:nilnil // absent
	}
	v := &HeldMoneyView{AmountPaise: offer.FreedPaise, Receipts: q.Earmarked, BlockedBy: string(offer.Blocker)}
	for _, c := range offer.Choices {
		v.Choices = append(v.Choices, string(c))
	}
	return v, nil
}
