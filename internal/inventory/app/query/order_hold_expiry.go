package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HeldStockReader counts the batches an order still holds units on whose printed
// expiry month is over on a given business day.
type HeldStockReader interface {
	CountExpiredBatchesHeldByOrder(ctx context.Context, tenantID tenant.ID, orderRef string, today time.Time) (int64, error)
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
	TenantID tenant.ID
	OrderID  string
}

// Handle is true when any batch the order holds is past its printed expiry on
// the company's business day. An order that holds nothing is false.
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
	n, err := h.reader.CountExpiredBatchesHeldByOrder(ctx, tenantID, orderID, w.Today)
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

// HeldMRPReader answers a batch an order still holds units on that carries no printed MRP.
type HeldMRPReader interface {
	FirstHeldBatchWithoutMRP(ctx context.Context, tenantID tenant.ID, orderRef string) (BatchRef, bool, error)
}

// OrderHoldMRPHandler answers Orders' pre-invoice question: does this order hold a batch without a
// printed MRP (an imported batch)? The invoice prints each batch's MRP and checks the sale rate
// against it, so such a batch is the gap that stops it (Ruling 9). The composition root binds Orders'
// port to it; the read joins the invoice's transaction.
type OrderHoldMRPHandler struct {
	reader HeldMRPReader
}

// NewOrderHoldMRPHandler wires the handler.
func NewOrderHoldMRPHandler(reader HeldMRPReader) OrderHoldMRPHandler {
	if reader == nil {
		panic("query: NewOrderHoldMRPHandler reader required")
	}
	return OrderHoldMRPHandler{reader: reader}
}

// OrderHoldMRPQuery is the input of [OrderHoldMRPHandler]: the company and the order (its id, the
// movements' source reference).
type OrderHoldMRPQuery struct {
	TenantID tenant.ID
	OrderID  string
}

// HeldWithoutMRP is the answer of [OrderHoldMRPHandler]: Found and the batch when the order holds
// one without a printed MRP.
type HeldWithoutMRP struct {
	Batch BatchRef
	Found bool
}

// Handle answers the held batch without an MRP (the lowest batch number); Found is false when every
// held batch has one, or the order holds nothing.
func (h OrderHoldMRPHandler) Handle(ctx context.Context, q OrderHoldMRPQuery) (HeldWithoutMRP, error) {
	if q.TenantID.IsZero() {
		return HeldWithoutMRP{}, errors.New("order hold mrp: tenant id required")
	}
	if q.OrderID == "" {
		return HeldWithoutMRP{}, errors.New("order hold mrp: order id required")
	}
	b, ok, err := h.reader.FirstHeldBatchWithoutMRP(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return HeldWithoutMRP{}, fmt.Errorf("order hold mrp: %w", err)
	}
	return HeldWithoutMRP{Batch: b, Found: ok}, nil
}
