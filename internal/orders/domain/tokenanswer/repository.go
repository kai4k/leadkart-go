package tokenanswer

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — the order has not answered the receipt.
var ErrNotFound = errors.New("tokenanswer: not found")

// ErrAlreadyAnswered — the receipt has its answer already (the (tenant, receipt) key).
var ErrAlreadyAnswered = errors.New("tokenanswer: already answered")

// Repository persists [Answer]s. An answer is written once and never changed or deleted.
//
// arch-test:append-only table=orders.order_token_answers — the order answers a token receipt once; a redelivery reads it back (ADR 0086).
type Repository interface {
	// Add writes the answer in the order's transaction on ctx; a second answer to one receipt is [ErrAlreadyAnswered].
	Add(ctx context.Context, a *Answer) error
	// GetByID returns the answer to the receipt, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, receiptID ID) (*Answer, error)
}
