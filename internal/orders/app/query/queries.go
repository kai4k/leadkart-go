// Package query holds Orders read-side handlers per TDL canon. Strict CQRS
// (ADR 0067): every handler returns a flat *View / []View read model, never a
// domain aggregate; the port maps the View straight to its wire DTO.
package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ErrOrderNotFound / ErrQuotationNotFound / ErrInvoiceNotFound surface when no
// row exists in the caller's tenant scope.
var (
	ErrOrderNotFound     = errors.New("orders query: order not found")
	ErrQuotationNotFound = errors.New("orders query: quotation not found")
	ErrInvoiceNotFound   = errors.New("orders query: invoice not found")
)

// ----- Read models ----------------------------------------------------------

// LineItemView is the read shape of one order/invoice line.
type LineItemView struct {
	ProductID     string
	SKU           string
	Description   string
	Quantity      int32
	UnitMrpPaise  int64
	UnitSalePaise int64
	GstRateBps    int32
}

// OrderView is the read projection of an Order aggregate.
type OrderView struct {
	ID                  string
	TenantID            string
	ApprovedQuotationID string
	CustomerLeadID      string
	State               string
	Items               []LineItemView
	SubtotalPaise       int64
	TaxPaise            int64
	GrandTotalPaise     int64
	InvoiceID           string
	ConsignmentNoteID   string
	ConfirmedAt         *time.Time
	PackedAt            *time.Time
	InvoicedAt          *time.Time
	DispatchedAt        *time.Time
	DeliveredAt         *time.Time
	CompletedAt         *time.Time
	CancelledAt         *time.Time
	CancellationReason  string
	CreatedAt           time.Time
}

// QuotationView is the read projection of a Quotation aggregate (current
// revision only; full history is an admin concern, not the default read).
type QuotationView struct {
	ID              string
	TenantID        string
	CustomerLeadID  string
	State           string
	RevisionNumber  int64
	Items           []LineItemView
	RejectionReason string
	CreatedAt       time.Time
}

// InvoiceView is the read projection of an Invoice aggregate.
type InvoiceView struct {
	ID              string
	OrderID         string
	NumberDisplay   string
	Items           []LineItemView
	SubtotalPaise   int64
	TaxPaise        int64
	GrandTotalPaise int64
	IssuedAt        time.Time
}

// PaymentView is the read projection of a Payment aggregate.
type PaymentView struct {
	ID                string
	OrderID           string
	Kind              string
	Method            string
	AmountPaise       int64
	ExternalReference string
	ReceivedAt        time.Time
}

func lineItemsView(items []quotation.LineItem) []LineItemView {
	out := make([]LineItemView, len(items))
	for i, li := range items {
		out[i] = LineItemView{
			ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps,
		}
	}
	return out
}

// ----- GetOrder -------------------------------------------------------------

// GetOrderQuery selects a single order by ID under tenant scope. Scope is the
// caller's lead scope (leadscope, ADR 0075): an order on a lead outside it is
// [ErrOrderNotFound], exactly as an order that does not exist. The zero Scope
// sees nothing.
type GetOrderQuery struct {
	TenantID tenant.ID
	OrderID  order.ID
	Scope    leadscope.Scope
}

// GetOrderHandler runs the single-order read.
type GetOrderHandler struct {
	orders order.Repository
	leads  leadscope.LeadSource
}

// NewGetOrderHandler wires the handler. leads answers who a lead is assigned to.
func NewGetOrderHandler(orders order.Repository, leads leadscope.LeadSource) GetOrderHandler {
	if orders == nil {
		panic("query: NewGetOrderHandler orders required")
	}
	if leads == nil {
		panic("query: NewGetOrderHandler leads required")
	}
	return GetOrderHandler{orders: orders, leads: leads}
}

// Handle returns the order read model or [ErrOrderNotFound].
func (h GetOrderHandler) Handle(ctx context.Context, q GetOrderQuery) (*OrderView, error) {
	o, err := h.orders.GetByID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		if errors.Is(err, order.ErrNotFound) {
			return nil, ErrOrderNotFound
		}
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	visible, err := q.Scope.CanSeeLead(ctx, h.leads, tenancy.ID(q.TenantID), o.CustomerLeadID().String())
	if err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	if !visible {
		return nil, ErrOrderNotFound
	}
	v := OrderViewOf(o)
	return &v, nil
}

// ----- GetQuotation ---------------------------------------------------------

// GetQuotationQuery selects a single quotation by ID under tenant scope. Scope
// is the caller's lead scope, as for [GetOrderQuery].
type GetQuotationQuery struct {
	TenantID    tenant.ID
	QuotationID quotation.ID
	Scope       leadscope.Scope
}

// GetQuotationHandler runs the single-quotation read.
type GetQuotationHandler struct {
	quotations quotation.Repository
	leads      leadscope.LeadSource
}

// NewGetQuotationHandler wires the handler. leads answers who a lead is assigned to.
func NewGetQuotationHandler(quotations quotation.Repository, leads leadscope.LeadSource) GetQuotationHandler {
	if quotations == nil {
		panic("query: NewGetQuotationHandler quotations required")
	}
	if leads == nil {
		panic("query: NewGetQuotationHandler leads required")
	}
	return GetQuotationHandler{quotations: quotations, leads: leads}
}

// Handle returns the quotation read model or [ErrQuotationNotFound].
func (h GetQuotationHandler) Handle(ctx context.Context, q GetQuotationQuery) (*QuotationView, error) {
	quo, err := h.quotations.GetByID(ctx, q.TenantID, q.QuotationID)
	if err != nil {
		if errors.Is(err, quotation.ErrNotFound) {
			return nil, ErrQuotationNotFound
		}
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	visible, err := q.Scope.CanSeeLead(ctx, h.leads, tenancy.ID(q.TenantID), quo.CustomerLeadID().String())
	if err != nil {
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	if !visible {
		return nil, ErrQuotationNotFound
	}
	v := QuotationViewOf(quo)
	return &v, nil
}

// ----- GetInvoiceByOrder ----------------------------------------------------

// GetInvoiceByOrderQuery selects the invoice attached to an order.
type GetInvoiceByOrderQuery struct {
	TenantID tenant.ID
	OrderID  order.ID
}

// GetInvoiceByOrderHandler runs the by-order invoice read.
type GetInvoiceByOrderHandler struct{ invoices invoice.Repository }

// NewGetInvoiceByOrderHandler wires the handler.
func NewGetInvoiceByOrderHandler(invoices invoice.Repository) GetInvoiceByOrderHandler {
	if invoices == nil {
		panic("query: NewGetInvoiceByOrderHandler invoices required")
	}
	return GetInvoiceByOrderHandler{invoices: invoices}
}

// Handle returns the invoice read model or [ErrInvoiceNotFound].
func (h GetInvoiceByOrderHandler) Handle(ctx context.Context, q GetInvoiceByOrderQuery) (*InvoiceView, error) {
	inv, err := h.invoices.GetByOrderID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		if errors.Is(err, invoice.ErrNotFound) {
			return nil, ErrInvoiceNotFound
		}
		return nil, fmt.Errorf("orders get_invoice_by_order: %w", err)
	}
	v := InvoiceView{
		ID:              inv.ID().String(),
		OrderID:         inv.OrderID().String(),
		NumberDisplay:   inv.Number().String(),
		Items:           lineItemsView(inv.LineItems()),
		SubtotalPaise:   inv.SubtotalPaise(),
		TaxPaise:        inv.TaxPaise(),
		GrandTotalPaise: inv.GrandTotalPaise(),
		IssuedAt:        inv.IssuedAt(),
	}
	return &v, nil
}

// ----- ListPaymentsByOrder --------------------------------------------------

// ListPaymentsByOrderQuery selects an order's payments in receipt order.
type ListPaymentsByOrderQuery struct {
	TenantID tenant.ID
	OrderID  order.ID
}

// ListPaymentsByOrderHandler runs the payments read.
type ListPaymentsByOrderHandler struct{ payments payment.Repository }

// NewListPaymentsByOrderHandler wires the handler.
func NewListPaymentsByOrderHandler(payments payment.Repository) ListPaymentsByOrderHandler {
	if payments == nil {
		panic("query: NewListPaymentsByOrderHandler payments required")
	}
	return ListPaymentsByOrderHandler{payments: payments}
}

// Handle returns the order's payment read models.
func (h ListPaymentsByOrderHandler) Handle(ctx context.Context, q ListPaymentsByOrderQuery) ([]PaymentView, error) {
	ps, err := h.payments.ListByOrder(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return nil, fmt.Errorf("orders list_payments: %w", err)
	}
	out := make([]PaymentView, 0, len(ps))
	for _, p := range ps {
		out = append(out, PaymentView{
			ID:                p.ID().String(),
			OrderID:           p.OrderID().String(),
			Kind:              p.Kind().String(),
			Method:            p.Method().String(),
			AmountPaise:       p.AmountPaise(),
			ExternalReference: p.ExternalReference(),
			ReceivedAt:        p.ReceivedAt(),
		})
	}
	return out, nil
}

// OrderViewOf maps an Order aggregate to its read model. The list readers use
// it too, so the list and the single read can never disagree on a field.
func OrderViewOf(o *order.Order) OrderView {
	return OrderView{
		ID:                  o.ID().String(),
		TenantID:            o.TenantID().String(),
		ApprovedQuotationID: o.ApprovedQuotationID().String(),
		CustomerLeadID:      o.CustomerLeadID().String(),
		State:               o.State().String(),
		Items:               lineItemsView(o.ConfirmedItems()),
		SubtotalPaise:       o.SubtotalPaise(),
		TaxPaise:            o.TaxPaise(),
		GrandTotalPaise:     o.GrandTotalPaise(),
		InvoiceID:           o.InvoiceID(),
		ConsignmentNoteID:   o.ConsignmentNoteID(),
		ConfirmedAt:         o.ConfirmedAt(),
		PackedAt:            o.PackedAt(),
		InvoicedAt:          o.InvoicedAt(),
		DispatchedAt:        o.DispatchedAt(),
		DeliveredAt:         o.DeliveredAt(),
		CompletedAt:         o.CompletedAt(),
		CancelledAt:         o.CancelledAt(),
		CancellationReason:  o.CancellationReason(),
		CreatedAt:           o.CreatedAt(),
	}
}

// QuotationViewOf maps a Quotation aggregate (current revision) to its read model.
func QuotationViewOf(quo *quotation.Quotation) QuotationView {
	rev := quo.CurrentRevision()
	return QuotationView{
		ID:              quo.ID().String(),
		TenantID:        quo.TenantID().String(),
		CustomerLeadID:  quo.CustomerLeadID().String(),
		State:           quo.State().String(),
		RevisionNumber:  rev.Number,
		Items:           lineItemsView(rev.Items),
		RejectionReason: quo.RejectionReason(),
		CreatedAt:       quo.CreatedAt(),
	}
}
