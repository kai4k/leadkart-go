package payment

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrNotFound — no row for the supplied (tenantID, id). Map to HTTP 404.
var ErrNotFound = errors.New("payment: not found")

// ErrAlreadyExistsForExternalReference — duplicate (tenant_id,
// external_reference). Idempotency catch for retried webhooks; fires only when
// ExternalReference is non-empty.
var ErrAlreadyExistsForExternalReference = errors.New("payment: already exists for external reference")

// Repository persists [Payment] aggregates. Append-only — no UpdateByID.
//
// arch-test:append-only table=orders.payments — each receipt is a new row, a refund is a new row (ADR 0063 §3).
type Repository interface {
	// Add persists a new payment and refreshes the receivable of the order or opening receivable it
	// pays, in one transaction, returning
	// [ErrAlreadyExistsForExternalReference] on a duplicate ExternalReference.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the aggregate or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)

	// ListByOrder returns the order's payments in receipt order; empty, not
	// error, when none.
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID order.ID) ([]*Payment, error)

	// ListByOpeningReceivable returns the opening receivable's payments in receipt order; empty, not
	// error, when none.
	ListByOpeningReceivable(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) ([]*Payment, error)
}
