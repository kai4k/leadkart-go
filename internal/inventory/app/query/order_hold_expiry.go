package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// HeldStockReader counts the batches an order still holds units on that expire
// before minSellable, the first expiry that may still be sold.
type HeldStockReader interface {
	CountUnsellableBatchesHeldByOrder(ctx context.Context, tenantID tenancy.ID, orderRef string, minSellable time.Time) (int64, error)
}

// OrderHoldExpiryHandler answers Orders' pre-pack question: does this order hold
// stock that may no longer be sold? The composition root binds Orders' port to it.
type OrderHoldExpiryHandler struct {
	reader HeldStockReader
	policy PolicyReader
	now    func() time.Time
}

// NewOrderHoldExpiryHandler wires the handler.
func NewOrderHoldExpiryHandler(reader HeldStockReader, policy PolicyReader, now func() time.Time) OrderHoldExpiryHandler {
	if reader == nil {
		panic("query: NewOrderHoldExpiryHandler reader required")
	}
	requireWindow("NewOrderHoldExpiryHandler", policy, now)
	return OrderHoldExpiryHandler{reader: reader, policy: policy, now: now}
}

// OrderHoldExpiryQuery names the order whose held stock is checked.
type OrderHoldExpiryQuery struct {
	TenantID tenancy.ID
	OrderID  string
}

// Handle is true when any batch the order holds may not be sold on the company's
// business day: inside its no-sale window or past its printed expiry. An order that holds nothing is false.
func (h OrderHoldExpiryHandler) Handle(ctx context.Context, q OrderHoldExpiryQuery) (bool, error) {
	tenantID, orderID := q.TenantID, q.OrderID
	if tenantID.IsZero() {
		return false, errors.New("order hold expiry: tenant id required")
	}
	if orderID == "" {
		return false, errors.New("order hold expiry: order id required")
	}
	w, err := saleWindow(ctx, h.policy, tenantID, h.now())
	if err != nil {
		return false, fmt.Errorf("order hold expiry: %w", err)
	}
	n, err := h.reader.CountUnsellableBatchesHeldByOrder(ctx, tenantID, orderID, w.MinSellable)
	if err != nil {
		return false, fmt.Errorf("order hold expiry: %w", err)
	}
	return n > 0, nil
}

// BatchRef names a batch: its id and its printed batch number.
type BatchRef struct {
	ID     string
	Number string
}

// HeldGap is a batch an order holds that misses a field the invoice prints, and that field (batch_number or
// mrp).
type HeldGap struct {
	Batch BatchRef
	Field string
}

// HeldInvoiceGapReader answers a batch an order still holds units on that misses a field the invoice
// prints: its batch number first, else its printed MRP.
type HeldInvoiceGapReader interface {
	FirstHeldBatchMissingForInvoice(ctx context.Context, tenantID tenancy.ID, orderRef string) (HeldGap, bool, error)
}

// OrderHoldInvoiceGapHandler answers Orders' pre-invoice question: does this order hold a batch without a
// batch number (owner 2026-12-14: it is printed on every invoice) or a printed MRP (the sale rate is
// checked against it, Ruling 9), an imported batch? Such a batch is the gap that stops the invoice. The
// composition root binds Orders' port to it; the read joins the invoice's transaction.
type OrderHoldInvoiceGapHandler struct {
	reader HeldInvoiceGapReader
}

// NewOrderHoldInvoiceGapHandler wires the handler.
func NewOrderHoldInvoiceGapHandler(reader HeldInvoiceGapReader) OrderHoldInvoiceGapHandler {
	if reader == nil {
		panic("query: NewOrderHoldInvoiceGapHandler reader required")
	}
	return OrderHoldInvoiceGapHandler{reader: reader}
}

// OrderHoldInvoiceGapQuery is the input of [OrderHoldInvoiceGapHandler]: the company and the order (its id, the
// movements' source reference).
type OrderHoldInvoiceGapQuery struct {
	TenantID tenancy.ID
	OrderID  string
}

// HeldInvoiceGap is the answer of [OrderHoldInvoiceGapHandler]: Found, the batch and the field it misses
// when the order holds one without a batch number or a printed MRP.
type HeldInvoiceGap struct {
	Batch BatchRef
	Field string
	Found bool
}

// Handle answers the held batch that misses a field the invoice prints (a missing batch number first,
// then the lowest batch number); Found is false when every held batch has both, or the order holds nothing.
func (h OrderHoldInvoiceGapHandler) Handle(ctx context.Context, q OrderHoldInvoiceGapQuery) (HeldInvoiceGap, error) {
	if q.TenantID.IsZero() {
		return HeldInvoiceGap{}, errors.New("order hold invoice gap: tenant id required")
	}
	if q.OrderID == "" {
		return HeldInvoiceGap{}, errors.New("order hold invoice gap: order id required")
	}
	g, ok, err := h.reader.FirstHeldBatchMissingForInvoice(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return HeldInvoiceGap{}, fmt.Errorf("order hold invoice gap: %w", err)
	}
	return HeldInvoiceGap{Batch: g.Batch, Field: g.Field, Found: ok}, nil
}
