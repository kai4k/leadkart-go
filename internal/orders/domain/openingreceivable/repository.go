package openingreceivable

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no opening receivable for the (tenant, id) pair (404).
var ErrNotFound = errors.New("openingreceivable: not found")

// Repository persists [OpeningReceivable] entries. APPEND-ONLY: an entry is posted once and never
// changed or deleted (no UpdateByID); a mistake is answered by a new document.
type Repository interface {
	// AddMany posts the entries in one multi-row insert (ADR 0080: unnest, never COPY) and writes each
	// one's receivable in the same transaction. Every entry belongs to tenantID. It joins the
	// transaction on ctx when there is one.
	AddMany(ctx context.Context, tenantID tenant.ID, rs []*OpeningReceivable) error

	// GetByID returns the entry or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*OpeningReceivable, error)
}
