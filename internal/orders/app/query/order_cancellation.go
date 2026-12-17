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
//
// ReturnedAfterSettlementPaise is the cheque money the bank returned on the order after its settlement was recorded (a
// cleared cheque that bounced late): the bank's fact is written, the settlement is never undone by itself, and the person
// decides. TransferReceiptID names the settlement's order_transfer receipt while it stands, when the money was kept as an
// advance and some of it came back: the advance it left unfunded, which the person may cancel.
type CancellationView struct {
	Money                        string
	Settlement                   string
	FailureReason                string
	KeptPaise                    int64
	RefundedPaise                int64
	Stalled                      bool
	ReturnedAfterSettlementPaise int64
	TransferReceiptID            string
}

// SettlementLoader reads an order's cancel settlement.
type SettlementLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, orderID cancelsettlement.ID) (*cancelsettlement.Settlement, error)
}

// ReturnsAfterSettlement is what the bank returned on a cancelled order after its settlement: the cheque returns recorded
// since, and the settlement's order_transfer receipt while it stands ("" when there is none).
type ReturnsAfterSettlement struct {
	ReturnedPaise     int64
	TransferReceiptID string
}

// SettlementAftermathReader reads, in one statement from the order's own rows, the cheque returns recorded on the order
// after settledAt and the order_transfer receipt the settlement wrote, if it stands.
type SettlementAftermathReader interface {
	GetReturnsAfterSettlement(ctx context.Context, tid tenant.ID, orderID string, settledAt time.Time) (ReturnsAfterSettlement, error)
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
	aftermath   SettlementAftermathReader
	now         func() time.Time
}

// NewOrderCancellationHandler wires the handler. Every dependency is required.
func NewOrderCancellationHandler(settlements SettlementLoader, aftermath SettlementAftermathReader, now func() time.Time) OrderCancellationHandler {
	if settlements == nil || aftermath == nil || now == nil {
		panic("query: NewOrderCancellationHandler needs the settlements, the aftermath reader and a clock")
	}
	return OrderCancellationHandler{settlements: settlements, aftermath: aftermath, now: now}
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
		v.Stalled = messaging.SagaStalled(true, o.CancelRequestedAt, h.now())
		return OrderCancellationResult{Cancellation: v}, nil
	case err != nil:
		return OrderCancellationResult{}, fmt.Errorf("orders cancellation: %w", err)
	}
	v.Settlement, v.KeptPaise, v.RefundedPaise = SettlementSettled, s.KeptPaise(), s.RefundedPaise()
	if s.Outcome() == cancelsettlement.Failed {
		v.Settlement, v.FailureReason = SettlementFailed, string(s.FailureReason())
	}
	after, err := h.aftermath.GetReturnsAfterSettlement(ctx, q.TenantID, o.ID, s.SettledAt())
	if err != nil {
		return OrderCancellationResult{}, fmt.Errorf("orders cancellation: returns after the settlement: %w", err)
	}
	v.ReturnedAfterSettlementPaise = after.ReturnedPaise
	if after.ReturnedPaise > 0 && s.Money() == cancelsettlement.MoneyKeep {
		v.TransferReceiptID = after.TransferReceiptID // the advance the return left unfunded
	}
	return OrderCancellationResult{Cancellation: v}, nil
}
