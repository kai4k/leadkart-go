package sourcekey

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrTaken is returned when a key is already claimed: nothing of the claim is written.
var ErrTaken = errors.New("sourcekey: already claimed")

// Ledger stores claimed keys (imports.source_keys). It is append-only: no key is changed or deleted.
// Every method joins the tenant transaction on ctx, else opens one of its own.
type Ledger interface {
	// AddAll claims keys, one statement for all of them; [ErrTaken] when any is claimed already
	// (by another import, or by a concurrent transaction that committed first).
	AddAll(ctx context.Context, tenantID tenant.ID, keys []Key) error

	// GetByKeys answers the claimed keys of kind among keys (absent ones are left out).
	GetByKeys(ctx context.Context, tenantID tenant.ID, kind string, keys []string) ([]Key, error)
}
