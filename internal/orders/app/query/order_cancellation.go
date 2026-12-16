package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
)

// The settlement states of a cancelled order's money, as the order read shows them.
const (
	SettlementPending = "pending"
	SettlementSettled = "settled"
	SettlementFailed  = "failed"
)

// CancellationView is a cancelled order's money on the order read: what the person chose for it (none, keep_as_advance,
// refund) and where its settlement stands. Pending until the settlement runs (Stalled once it has waited longer than
// [messaging.SagaStallAfter]; ADR 0086 §5: pending is visible and never timed out); settled with what was kept as an
// advance and what was refunded; failed with why (the invoice is still reversed and the receipts released, so their
// money is on account; only the money choice failed, nothing kept or refunded: the person acts by hand).
type CancellationView struct {
	Money         string
	Settlement    string
	FailureReason string
	KeptPaise     int64
	RefundedPaise int64
	Stalled       bool
}

// SettlementLoader reads an order's cancel settlement.
type SettlementLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, orderID cancelsettlement.ID) (*cancelsettlement.Settlement, error)
}

// OrderCancellationQuery is the order as the order read loaded it.
type OrderCancellationQuery struct {
	TenantID tenant.ID
	Order    OrderView
}

// OrderCancellationHandler serves the order read's cancellation. The caller has already read the order under its lead
// scope.
type OrderCancellationHandler struct {
	settlements SettlementLoader
	now         func() time.Time
}

// NewOrderCancellationHandler wires the handler. Every dependency is required.
func NewOrderCancellationHandler(settlements SettlementLoader, now func() time.Time) OrderCancellationHandler {
	if settlements == nil || now == nil {
		panic("query: NewOrderCancellationHandler needs the settlements and a clock")
	}
	return OrderCancellationHandler{settlements: settlements, now: now}
}

// OrderCancellationResult is the order read's cancellation: nil for an order that is not cancelled.
type OrderCancellationResult struct {
	Cancellation *CancellationView
}

// Handle answers the cancelled order's money and its settlement.
func (h OrderCancellationHandler) Handle(ctx context.Context, q OrderCancellationQuery) (OrderCancellationResult, error) {
	o := q.Order
	if o.CancelledAt == nil {
		return OrderCancellationResult{}, nil
	}
	v := &CancellationView{Money: string(cancelsettlement.MoneyNone), Settlement: SettlementPending}
	if o.CancelMoney != "" {
		v.Money = o.CancelMoney
	}
	s, err := h.settlements.GetByID(ctx, q.TenantID, cancelsettlement.ID(o.ID))
	switch {
	case errors.Is(err, cancelsettlement.ErrNotFound):
		v.Stalled = messaging.SagaStalled(true, *o.CancelledAt, h.now())
		return OrderCancellationResult{Cancellation: v}, nil
	case err != nil:
		return OrderCancellationResult{}, fmt.Errorf("orders cancellation: %w", err)
	}
	v.Settlement, v.KeptPaise, v.RefundedPaise = SettlementSettled, s.KeptPaise(), s.RefundedPaise()
	if s.Outcome() == cancelsettlement.Failed {
		v.Settlement, v.FailureReason = SettlementFailed, string(s.FailureReason())
	}
	return OrderCancellationResult{Cancellation: v}, nil
}
