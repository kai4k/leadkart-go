package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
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
	// AppliedPaise is what of an applied receipt reached the order's invoice (its live applications to it): at most the
	// receipt's amount, less when the invoice owed less (F12), 0 before it is applied and for a cheque line.
	AppliedPaise int64
	// Earmark is where a receipt stands with the order: pending (the order has not answered), held, applied (set against
	// the invoice) or released; "" for a cheque line.
	Earmark string
	// Applying is true while the order is invoiced and its receipt is still held: the invoice's money step applies it.
	Applying bool
	// Stalled is true when a pending receipt, or an application, has waited longer than [messaging.SagaStallAfter]
	// (ADR 0086 §5: pending is visible and never timed out).
	Stalled bool
}

// StalledReceiptView is a receipt earmarked to the order that has waited past the saga's stall time: pending (the order's
// answer, or the money side's hold or release of it, has not arrived), or held while its application to the invoice
// waits. Since is when the wait began (the receipt's recording, or the order's invoicing).
type StalledReceiptView struct {
	ReceiptID string
	Number    string
	Earmark   string
	Since     time.Time
}

// OrderTokenResult is the order read's token and every receipt earmarked to the order that has stalled, the token's
// included (Task 7 review I1: a receipt behind another token, waiting for its refusal, is seen too).
type OrderTokenResult struct {
	Token           *OrderTokenView
	StalledReceipts []StalledReceiptView
	// Earmarked is every receipt earmarked to the order (pending or held), oldest id first: what a cancel would release.
	Earmarked []HeldReceiptView
}

// TokenReceiptReadModel loads a receipt or a handful, and lists the receipts still earmarked to an order (pending or held).
type TokenReceiptReadModel interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id receipt.ID) (*receipt.Receipt, error)
	ListEarmarkedByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]receipt.ID, error)
	GetByIDs(ctx context.Context, tenantID tenant.ID, ids []receipt.ID) ([]*receipt.Receipt, error)
}

// ApplicationLoader lists a source's applications that stand.
type ApplicationLoader interface {
	ListLiveBySource(ctx context.Context, tenantID tenant.ID, sourceID string) ([]*creditapplication.Application, error)
}

// OrderTokenQuery is the order as the order read loaded it (no second load, Task 7 review Minor 3).
type OrderTokenQuery struct {
	TenantID tenant.ID
	Order    OrderView
}

// OrderTokenHandler serves the order read's token. The caller has already read the order under its lead scope. The
// token's money is read from the receipt or the payment rows, never taken from the order's ref alone: the ref names the
// money that paid the token, not that the money is still there.
type OrderTokenHandler struct {
	receipts TokenReceiptReadModel
	payments PaymentLoader
	cheques  ChequeLoader
	apps     ApplicationLoader
	now      func() time.Time
}

// NewOrderTokenHandler wires the handler. Every dependency is required.
func NewOrderTokenHandler(receipts TokenReceiptReadModel, payments PaymentLoader, cheques ChequeLoader, apps ApplicationLoader,
	now func() time.Time) OrderTokenHandler {
	if receipts == nil || payments == nil || cheques == nil || apps == nil || now == nil {
		panic("query: NewOrderTokenHandler needs the receipts, the payments, the cheques, the applications and a clock")
	}
	return OrderTokenHandler{receipts: receipts, payments: payments, cheques: cheques, apps: apps, now: now}
}

// Handle returns the order's token (the money its ref names, else its oldest receipt still waiting for the order's
// answer, else none: no token yet, or one taken by hand, which names no money) and every earmarked receipt that stalled.
func (h OrderTokenHandler) Handle(ctx context.Context, q OrderTokenQuery) (OrderTokenResult, error) {
	o := q.Order
	ids, err := h.receipts.ListEarmarkedByOrder(ctx, q.TenantID, o.ID)
	if err != nil {
		return OrderTokenResult{}, fmt.Errorf("orders order_token: list the earmarked receipts: %w", err)
	}
	rows, err := h.receipts.GetByIDs(ctx, q.TenantID, ids) // one read, in id order
	if err != nil {
		return OrderTokenResult{}, fmt.Errorf("orders order_token: read the earmarked receipts: %w", err)
	}
	now := h.now()
	var out OrderTokenResult
	earmarked := make(map[receipt.ID]*receipt.Receipt, len(rows))
	for _, r := range rows {
		earmarked[r.ID()] = r
		out.Earmarked = append(out.Earmarked, HeldReceiptView{ID: r.ID().String(), Number: r.Number(), AmountPaise: r.AmountPaise()})
		if since, stalled := receiptStall(o, r, now); stalled {
			out.StalledReceipts = append(out.StalledReceipts, StalledReceiptView{ReceiptID: r.ID().String(), Number: r.Number(),
				Earmark: string(r.Earmark()), Since: since})
		}
	}
	switch {
	case o.TokenKind == string(order.TokenReceipt):
		out.Token, err = h.receiptToken(ctx, q.TenantID, o, earmarked, receipt.ID(o.TokenID), now)
	case o.TokenKind == string(order.TokenChequePayment):
		out.Token, err = h.chequeToken(ctx, q.TenantID, o, payment.ID(o.TokenID))
	case len(ids) > 0:
		out.Token, err = h.receiptToken(ctx, q.TenantID, o, earmarked, ids[0], now)
	}
	if err != nil {
		return OrderTokenResult{}, fmt.Errorf("orders order_token: %w", err)
	}
	return out, nil
}

// receiptStall is whether the earmarked receipt r has waited past the stall time, and since when: pending since it was
// recorded (or last asked again), or held since the order was invoiced or the application was last asked for again (its
// application waits). Held before the invoice is no wait.
func receiptStall(o OrderView, r *receipt.Receipt, now time.Time) (time.Time, bool) {
	switch {
	case r.Earmark() == receipt.EarmarkPending:
		return r.PendingSince(), messaging.SagaStalled(true, r.PendingSince(), now)
	case r.Earmark() == receipt.EarmarkHeld && o.InvoiceID != "" && o.InvoicedAt != nil:
		since := receipt.HeldSince(*o.InvoicedAt, r.PendingSince())
		return since, messaging.SagaStalled(true, since, now)
	}
	return time.Time{}, false
}

func (h OrderTokenHandler) receiptToken(ctx context.Context, tid tenant.ID, o OrderView, earmarked map[receipt.ID]*receipt.Receipt, id receipt.ID,
	now time.Time) (*OrderTokenView, error) {
	r, ok := earmarked[id]
	if !ok { // applied or released: no longer earmarked
		var err error
		if r, err = h.receipts.GetByID(ctx, tid, id); err != nil {
			return nil, fmt.Errorf("read the token receipt: %w", err)
		}
	}
	_, stalled := receiptStall(o, r, now)
	v := &OrderTokenView{Kind: string(order.TokenReceipt), ReceiptID: r.ID().String(), Number: r.Number(), AmountPaise: r.AmountPaise(),
		Earmark: string(r.Earmark()), Applying: o.InvoiceID != "" && r.Earmark() == receipt.EarmarkHeld, Stalled: stalled}
	if r.Earmark() == receipt.EarmarkApplied && o.InvoiceID != "" {
		apps, err := h.apps.ListLiveBySource(ctx, tid, r.ID().String())
		if err != nil {
			return nil, fmt.Errorf("read the token's applications: %w", err)
		}
		for _, a := range apps {
			if a.TargetKind() == creditapplication.TargetInvoice && a.TargetID() == o.InvoiceID {
				v.AppliedPaise += a.AmountPaise()
			}
		}
	}
	return v, nil
}

func (h OrderTokenHandler) chequeToken(ctx context.Context, tid tenant.ID, o OrderView, id payment.ID) (*OrderTokenView, error) {
	paid, err := h.payments.ListByOrder(ctx, tid, order.ID(o.ID))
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
