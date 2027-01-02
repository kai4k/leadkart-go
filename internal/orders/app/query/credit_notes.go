package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// CreditNoteView is the read projection of a credit note (LB-9), with its GST by line and head
// (GOR-I6).
type CreditNoteView struct {
	ID                string
	OrderID           string
	InvoiceID         string
	NumberDisplay     string
	Kind              string
	Reason            string
	TaxableValuePaise int64
	CGSTPaise         int64
	SGSTPaise         int64
	IGSTPaise         int64
	RoundOffPaise     int64
	AmountPaise       int64
	Lines             []CreditNoteLineView
	IssuedAt          time.Time
	// ReversesCreditNoteID is set on a debit note; Reversed on the credit note a debit note took back.
	ReversesCreditNoteID string
	Reversed             bool
	// Restock is set on a note that takes goods back.
	Restock *CreditNoteRestockView
}

// CreditNoteRestockView is the wait for Inventory to receive a note's returned goods: RestockedAt is zero until it does;
// Stalled once the wait is past [messaging.SagaStallAfter].
type CreditNoteRestockView struct {
	RequestedAt time.Time
	RestockedAt time.Time
	Stalled     bool
	// ReversalRequestedAt is set while Inventory is asked for the goods back, and kept with ReversalRefusal if it says no.
	ReversalRequestedAt time.Time
	ReversalRefusal     string
	ReversalStalled     bool
}

// CreditNoteLineView is one credited invoice line.
type CreditNoteLineView struct {
	Line      int
	ProductID string
	// Description is set on a line of a note against an opening bill only.
	Description       string
	HSNCode           string
	GSTRateBps        int32
	TaxableValuePaise int64
	CGSTPaise         int64
	SGSTPaise         int64
	IGSTPaise         int64
	Returns           []CreditNoteReturnView
}

// CreditNoteReturnView is units of one batch taken back on a line.
type CreditNoteReturnView struct {
	BatchID   string
	Qty       int64
	Condition string
	Free      bool
}

// creditNoteView projects a credit note of orderID; siblings are the notes on the same document.
func creditNoteView(orderID order.ID, n *creditnote.CreditNote, siblings []*creditnote.CreditNote, now time.Time) CreditNoteView {
	lines := make([]CreditNoteLineView, 0, len(n.Lines()))
	for _, l := range n.Lines() {
		returns := make([]CreditNoteReturnView, 0, len(l.Returns))
		for _, r := range l.Returns {
			returns = append(returns, CreditNoteReturnView{BatchID: r.BatchID, Qty: r.Qty, Condition: string(r.Condition), Free: r.Free})
		}
		lines = append(lines, CreditNoteLineView{
			Line: l.Line, ProductID: l.ProductID, Description: l.Description, HSNCode: l.HSN, GSTRateBps: l.GSTRateBps, TaxableValuePaise: l.TaxablePaise,
			CGSTPaise: l.Tax.CGST, SGSTPaise: l.Tax.SGST, IGSTPaise: l.Tax.IGST,
			Returns: returns,
		})
	}
	var restock *CreditNoteRestockView
	if r := n.Restock(); r != nil {
		restock = &CreditNoteRestockView{RequestedAt: r.RequestedAt(), RestockedAt: r.RestockedAt(), Stalled: stalled(StallRestock, !r.Done(), r.RequestedAt(), now),
			ReversalRequestedAt: r.Reversal().RequestedAt, ReversalRefusal: r.Reversal().Refusal,
			ReversalStalled: stalled(StallReversal, r.Reversal().Waiting(), r.Reversal().RequestedAt, now)}
	}
	return CreditNoteView{
		Restock: restock, ReversesCreditNoteID: n.ReversesID().String(), Reversed: creditnote.IsReversed(siblings, n.ID()),
		ID: n.ID().String(), OrderID: orderID.String(), InvoiceID: n.InvoiceID().String(),
		NumberDisplay: n.Number().String(), Kind: n.Kind().String(), Reason: n.Reason(),
		TaxableValuePaise: n.TaxablePaise(), CGSTPaise: n.Tax().CGST, SGSTPaise: n.Tax().SGST, IGSTPaise: n.Tax().IGST,
		RoundOffPaise: n.RoundOffPaise(), AmountPaise: n.AmountPaise(), Lines: lines, IssuedAt: n.IssuedAt(),
	}
}

// ListCreditNotesByOrderQuery selects the credit notes of an order. Scope is the caller's lead scope
// for the order, as for [GetInvoiceByOrderQuery].
type ListCreditNotesByOrderQuery struct {
	TenantID tenancy.ID
	OrderID  order.ID
	Scope    leadscope.Scope
}

// ListCreditNotesByOrderHandler runs the credit-notes read of one order.
type ListCreditNotesByOrderHandler struct {
	orders   OrderLoader
	invoices InvoiceLoader
	notes    CreditNoteLoader
	leads    LeadSource
	now      func() time.Time
}

// NewListCreditNotesByOrderHandler wires the handler.
func NewListCreditNotesByOrderHandler(orders OrderLoader, invoices InvoiceLoader, notes CreditNoteLoader, leads LeadSource, opts ...Option) ListCreditNotesByOrderHandler {
	if orders == nil || invoices == nil || notes == nil || leads == nil {
		panic("query: NewListCreditNotesByOrderHandler orders, invoices, notes and leads required")
	}
	return ListCreditNotesByOrderHandler{orders: orders, invoices: invoices, notes: notes, leads: leads, now: newSettings(opts).now}
}

// Handle returns the order's credit notes, oldest first. An order with no invoice yet has none (an
// empty list); an order that does not exist or is outside the scope is [ErrOrderNotFound].
func (h ListCreditNotesByOrderHandler) Handle(ctx context.Context, q ListCreditNotesByOrderQuery) ([]CreditNoteView, error) {
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, q.OrderID, q.Scope); err != nil {
		return nil, err
	}
	inv, err := h.invoices.GetByOrderID(ctx, q.TenantID, q.OrderID)
	if errors.Is(err, invoice.ErrNotFound) {
		return []CreditNoteView{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("orders list_credit_notes: %w", err)
	}
	notes, err := h.notes.ListByInvoice(ctx, q.TenantID, inv.ID())
	if err != nil {
		return nil, fmt.Errorf("orders list_credit_notes: %w", err)
	}
	out := make([]CreditNoteView, 0, len(notes))
	for _, n := range notes {
		out = append(out, creditNoteView(q.OrderID, n, notes, h.now()))
	}
	return out, nil
}
