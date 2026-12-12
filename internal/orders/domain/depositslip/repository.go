package depositslip

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists slips. It owns the transaction unless the caller's unit of work is open on ctx.
type Repository interface {
	// Add stores a new slip with its cheques; [ErrChequeOnOpenSlip] when one of them is on another draft.
	Add(ctx context.Context, s *Slip) error
	// GetByID returns the slip or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Slip, error)
	// UpdateByID loads the slip under a row lock, runs fn and persists when fn answers (true, nil).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Slip) (bool, error)) error
}
