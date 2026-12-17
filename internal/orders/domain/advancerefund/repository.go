package advancerefund

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// ErrNotFound — no advance refund for the (tenant, id) pair (404).
var ErrNotFound = errors.New("advancerefund: not found")

// Repository persists advance refunds and their reversals. A row is written once and never changed or deleted: a
// wrong refund is undone by adding its reversal.
//
// arch-test:append-only table=orders.advance_refunds — a refund is written once; a reversal is a new row (ADR 0071).
type Repository interface {
	// Add writes the refund or reversal and drains its events. A second reversal of one refund (the
	// (tenant_id, reverses_id) unique key) is [ErrAlreadyReversed] and writes nothing. Joins a surrounding
	// transaction.
	Add(ctx context.Context, r *Refund) error

	// GetByID returns the row with its ReversedByID (the reversal's id, or ""), or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Refund, error)

	// ListByReceipt returns the receipt's refunds and reversals, oldest first, each with its ReversedByID.
	ListByReceipt(ctx context.Context, tenantID tenant.ID, receiptID receipt.ID) ([]*Refund, error)

	// ListByOrder returns the refunds and reversals of the cancelled order's choice, oldest first.
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]*Refund, error)
}
