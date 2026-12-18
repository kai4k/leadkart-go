package query

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// ReceiptCancelView is what cancelling a receipt offers now, as the cancel command decides it: Refusal is why it cannot
// be cancelled (the receipt's own refusal, or the settling of an invoice it was applied to), nil when it can;
// OrderChoices what the person may choose for its order; Money, when cancel_order is offered, the money the order's
// cancel would free besides this receipt and the choices for it ([order.OfferCancelMoney]; its Receipts are empty).
type ReceiptCancelView struct {
	Refusal      error
	OrderChoices []string
	Money        *HeldMoneyView
}

// ReceiptCancelOfferHandler serves the receipt read's cancel offer from the rules the cancel runs: [receipt.Receipt.OfferCancel],
// [creditapplication.CheckNotSettling] on the invoices its live applications are in, and [order.OfferCancelMoney].
type ReceiptCancelOfferHandler struct {
	apps     ApplicationLoader
	balances creditapplication.BalanceReader
	money    CancelMoneyReader
}

// NewReceiptCancelOfferHandler wires the handler. Every reader is required.
func NewReceiptCancelOfferHandler(apps ApplicationLoader, balances creditapplication.BalanceReader, money CancelMoneyReader) ReceiptCancelOfferHandler {
	if apps == nil || balances == nil || money == nil {
		panic("query: NewReceiptCancelOfferHandler needs the applications, the balances and the money reader")
	}
	return ReceiptCancelOfferHandler{apps: apps, balances: balances, money: money}
}

// ReceiptCancelOfferQuery is receipt R and its order O (nil for none), both already read under the caller's scope.
type ReceiptCancelOfferQuery struct {
	TenantID tenant.ID
	Receipt  *receipt.Receipt
	Order    *order.Order
}

// Handle answers what cancelling the receipt offers now.
func (h ReceiptCancelOfferHandler) Handle(ctx context.Context, q ReceiptCancelOfferQuery) (ReceiptCancelView, error) {
	tid, r, o := q.TenantID, q.Receipt, q.Order
	var returned int64
	if r.FromOrderID() != "" {
		var err error
		if returned, err = h.money.ChequeReturnedSincePaise(ctx, tid, r.FromOrderID(), r.CreatedAt()); err != nil {
			return ReceiptCancelView{}, fmt.Errorf("orders receipt cancel offer: cheque returns: %w", err)
		}
	}
	offer := r.OfferCancel(o, returned)
	if offer.Refusal != nil {
		return ReceiptCancelView{Refusal: offer.Refusal}, nil
	}
	live, err := h.apps.ListLiveBySource(ctx, tid, r.ID().String())
	if err != nil {
		return ReceiptCancelView{}, fmt.Errorf("orders receipt cancel offer: applications: %w", err)
	}
	if refs := creditapplication.InvoiceRefs(live); len(refs) > 0 {
		// only whether an invoice is frozen is read: its date never is, so the business day's offset does not matter
		got, err := h.balances.Balances(ctx, tid, 0, refs)
		if err != nil {
			return ReceiptCancelView{}, fmt.Errorf("orders receipt cancel offer: invoices: %w", err)
		}
		if err := creditapplication.CheckNotSettling(got, refs); err != nil {
			return ReceiptCancelView{Refusal: err}, nil
		}
	}
	v := ReceiptCancelView{OrderChoices: make([]string, 0, len(offer.OrderChoices))}
	if slices.Contains(offer.OrderChoices, receipt.OrderCancel) {
		money, err := h.orderMoney(ctx, tid, r)
		if err != nil {
			return ReceiptCancelView{}, err
		}
		if money.BlockedBy != "" { // the cancel would refuse cancel_order: it is not offered
			offer.OrderChoices = slices.DeleteFunc(offer.OrderChoices, func(c receipt.OrderChoice) bool { return c == receipt.OrderCancel })
		}
		v.Money = money
	}
	for _, c := range offer.OrderChoices {
		v.OrderChoices = append(v.OrderChoices, string(c))
	}
	return v, nil
}

// orderMoney is the money cancelling the receipt's order frees besides the receipt, as the receipt cancel measures it.
func (h ReceiptCancelOfferHandler) orderMoney(ctx context.Context, tid tenant.ID, r *receipt.Receipt) (*HeldMoneyView, error) {
	facts, err := h.money.GetOrderMoneyFacts(ctx, tid, r.OrderID(), r.ID().String())
	if err != nil {
		return nil, fmt.Errorf("orders receipt cancel offer: the order's money: %w", err)
	}
	cheques, err := h.money.ListChequesInHandForOrder(ctx, tid, r.OrderID())
	if err != nil {
		return nil, fmt.Errorf("orders receipt cancel offer: cheques in hand: %w", err)
	}
	offer := order.OfferCancelMoney(facts, len(cheques))
	v := &HeldMoneyView{AmountPaise: offer.FreedPaise, Receipts: []HeldReceiptView{}, Choices: []string{}, BlockedBy: string(offer.Blocker)}
	for _, c := range offer.Choices {
		v.Choices = append(v.Choices, string(c))
	}
	return v, nil
}
